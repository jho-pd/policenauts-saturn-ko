package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const S = 2352

// extent: a run of absolute sectors stored in a file.
type extent struct {
	lba  int64 // absolute start sector
	n    int64 // sectors
	f    *os.File
	foff int64 // byte offset in file of the first sector
	ss   int64 // bytes per sector in the file: 2352 (raw/audio) or 2048 (iso user data)
}

type track struct {
	lba  int64 // absolute LBA of INDEX 01
	data bool
}

// Disc is a user's image seen as absolute sectors.
type Disc struct {
	ext    []extent
	tracks []track
	files  []*os.File
	desc   string
	path   string
}

func (d *Disc) Close() {
	for _, f := range d.files {
		f.Close()
	}
}

func (d *Disc) end() int64 {
	var e int64
	for _, x := range d.ext {
		if x.lba+x.n > e {
			e = x.lba + x.n
		}
	}
	return e
}

// sector returns raw 2352 bytes of absolute sector lba. Unstored sectors read as zero.
// Sectors stored as 2048-byte user data are rebuilt as MODE1 (header, EDC, ECC).
func (d *Disc) sector(lba int64, out []byte) error {
	for i := range out[:S] {
		out[i] = 0
	}
	for _, e := range d.ext {
		if lba < e.lba || lba >= e.lba+e.n {
			continue
		}
		off := e.foff + (lba-e.lba)*e.ss
		if e.ss == S {
			if _, err := e.f.ReadAt(out[:S], off); err != nil && err != io.EOF {
				return err
			}
		} else {
			if _, err := e.f.ReadAt(out[16:16+2048], off); err != nil && err != io.EOF {
				return err
			}
			buildMode1(out[:S], lba)
		}
		return nil
	}
	return nil
}

func msf(s string) (int64, error) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 3 {
		return 0, fmt.Errorf("bad time %q", s)
	}
	var v [3]int64
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return 0, err
		}
		v[i] = int64(n)
	}
	return (v[0]*60+v[1])*75 + v[2], nil
}

// waveData finds the PCM payload of a RIFF/WAVE file.
func waveData(f *os.File) (int64, int64, error) {
	var h [12]byte
	if _, err := f.ReadAt(h[:], 0); err != nil {
		return 0, 0, err
	}
	if string(h[0:4]) != "RIFF" || string(h[8:12]) != "WAVE" {
		return 0, 0, errors.New("WAVE 파일 형식이 아닙니다")
	}
	p := int64(12)
	for {
		var c [8]byte
		if _, err := f.ReadAt(c[:], p); err != nil {
			return 0, 0, errors.New("WAVE 파일에서 소리 데이터를 찾지 못했습니다")
		}
		n := int64(binary.LittleEndian.Uint32(c[4:]))
		if string(c[0:4]) == "fmt " {
			fm := make([]byte, 16)
			f.ReadAt(fm, p+8)
			ch := binary.LittleEndian.Uint16(fm[2:])
			rate := binary.LittleEndian.Uint32(fm[4:])
			bits := binary.LittleEndian.Uint16(fm[14:])
			if ch != 2 || rate != 44100 || bits != 16 {
				return 0, 0, errors.New("WAVE 파일이 CD 음질(44.1kHz 16비트 스테레오)이 아닙니다")
			}
		}
		if string(c[0:4]) == "data" {
			return p + 8, n, nil
		}
		p += 8 + n + n&1
	}
}

func openCue(path string) (*Disc, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	d := &Disc{desc: "CUE", path: path}
	type ftrack struct {
		idx01  int64
		pregap int64
		data   bool
		ss     int64
	}
	type cfile struct {
		f      *os.File
		off    int64 // byte offset of sector 0
		size   int64 // bytes of sector data
		tracks []*ftrack
	}
	var files []*cfile
	var cur *ftrack
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\ufeff"))
		up := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(up, "FILE "):
			name := line[5:]
			kind := ""
			if i := strings.Index(name, "\""); i >= 0 {
				if j := strings.LastIndex(name, "\""); j > i {
					kind = strings.ToUpper(strings.TrimSpace(name[j+1:]))
					name = name[i+1 : j]
				}
			} else if k := strings.LastIndex(name, " "); k > 0 {
				kind = strings.ToUpper(strings.TrimSpace(name[k+1:]))
				name = name[:k]
			}
			if kind == "MP3" || kind == "OGG" || kind == "FLAC" || kind == "AIFF" {
				d.Close()
				return nil, fmt.Errorf("압축된 음악 트랙(%s)은 지원하지 않습니다. BIN/WAV 형식 이미지를 써 주세요", kind)
			}
			fp := filepath.Join(dir, filepath.FromSlash(strings.ReplaceAll(name, "\\", "/")))
			f, err := os.Open(fp)
			if err != nil {
				f, err = os.Open(filepath.Join(dir, filepath.Base(fp)))
				if err != nil {
					d.Close()
					return nil, fmt.Errorf("cue에 적힌 파일을 찾을 수 없습니다: %s", name)
				}
			}
			d.files = append(d.files, f)
			st, _ := f.Stat()
			cf := &cfile{f: f, size: st.Size()}
			if kind == "WAVE" {
				off, n, err := waveData(f)
				if err != nil {
					d.Close()
					return nil, fmt.Errorf("%s: %v", filepath.Base(fp), err)
				}
				cf.off, cf.size = off, n
			}
			files = append(files, cf)
		case strings.HasPrefix(up, "TRACK "):
			if len(files) == 0 {
				d.Close()
				return nil, errors.New("cue 형식 오류 (FILE 없음)")
			}
			cur = &ftrack{data: !strings.Contains(up, "AUDIO"), ss: S}
			if strings.Contains(up, "/2048") {
				cur.ss = 2048
			} else if strings.Contains(up, "MODE2") {
				d.Close()
				return nil, errors.New("MODE2 트랙은 이 게임 이미지가 아닙니다")
			}
			files[len(files)-1].tracks = append(files[len(files)-1].tracks, cur)
		case strings.HasPrefix(up, "PREGAP ") && cur != nil:
			v, err := msf(line[7:])
			if err != nil {
				d.Close()
				return nil, err
			}
			cur.pregap = v
		case strings.HasPrefix(up, "INDEX 01 ") && cur != nil:
			v, err := msf(line[9:])
			if err != nil {
				d.Close()
				return nil, err
			}
			cur.idx01 = v
		}
	}
	var p int64
	for _, cf := range files {
		if len(cf.tracks) == 0 {
			continue
		}
		// a file holds sectors of one size (all tracks in one file share it)
		ss := cf.tracks[0].ss
		for _, t := range cf.tracks {
			if t.ss != ss {
				ss = S
			}
		}
		nsec := cf.size / ss
		last := int64(0)
		for _, t := range cf.tracks {
			if t.pregap > 0 {
				if t.idx01 > last {
					d.ext = append(d.ext, extent{p, t.idx01 - last, cf.f, cf.off + last*ss, ss})
					p += t.idx01 - last
					last = t.idx01
				}
				p += t.pregap
			}
			d.tracks = append(d.tracks, track{p + (t.idx01 - last), t.data})
		}
		if nsec > last {
			d.ext = append(d.ext, extent{p, nsec - last, cf.f, cf.off + last*ss, ss})
			p += nsec - last
		}
	}
	if len(d.tracks) == 0 {
		d.Close()
		return nil, errors.New("cue에 트랙이 없습니다")
	}
	d.normalize()
	return d, nil
}

func (d *Disc) normalize() {
	sh := d.tracks[0].lba
	if sh == 0 {
		return
	}
	for i := range d.ext {
		d.ext[i].lba -= sh
	}
	for i := range d.tracks {
		d.tracks[i].lba -= sh
	}
}

func openCCD(path string) (*Disc, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	base := strings.TrimSuffix(path, filepath.Ext(path))
	var f *os.File
	for _, ext := range []string{".img", ".IMG", ".Img"} {
		if f, err = os.Open(base + ext); err == nil {
			break
		}
	}
	if f == nil {
		return nil, errors.New("ccd와 같은 이름의 .img 파일을 찾을 수 없습니다")
	}
	st, _ := f.Stat()
	d := &Disc{desc: "CloneCD", files: []*os.File{f}, path: path}
	d.ext = []extent{{0, st.Size() / S, f, 0, S}}
	type ent struct {
		point   int
		plba    int64
		control int
	}
	var ents []ent
	var e *ent
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[Entry") {
			ents = append(ents, ent{point: -1})
			e = &ents[len(ents)-1]
			continue
		}
		if strings.HasPrefix(line, "[") {
			e = nil
			continue
		}
		if e == nil {
			continue
		}
		kv := strings.SplitN(line, "=", 2)
		if len(kv) != 2 {
			continue
		}
		v, err := strconv.ParseInt(strings.TrimSpace(kv[1]), 0, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSpace(kv[0]) {
		case "Point":
			e.point = int(v)
		case "PLBA":
			e.plba = v
		case "Control":
			e.control = int(v)
		}
	}
	for t := 1; t <= 99; t++ {
		found := false
		for _, x := range ents {
			if x.point == t {
				d.tracks = append(d.tracks, track{x.plba, x.control&4 != 0})
				found = true
				break
			}
		}
		if !found {
			break
		}
	}
	if len(d.tracks) == 0 {
		f.Close()
		return nil, errors.New("ccd에서 트랙 정보를 읽지 못했습니다")
	}
	d.normalize()
	return d, nil
}

// openRaw: a lone data-track file (.bin 2352 or .iso 2048) without a cue.
func openRaw(path string, ss int64) (*Disc, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, _ := f.Stat()
	d := &Disc{desc: "데이터 트랙 파일", files: []*os.File{f}, path: path}
	d.ext = []extent{{0, st.Size() / ss, f, 0, ss}}
	d.tracks = []track{{0, true}}
	return d, nil
}

// dataLen: number of sectors of the data track (track 1) as laid out in the image.
func (d *Disc) dataLen() int64 {
	if len(d.tracks) > 1 {
		return d.tracks[1].lba - 150
	}
	return d.end()
}

// audioStart: absolute sector where track 2 (with its 2-second pregap) begins, or -1.
func (d *Disc) audioStart() int64 {
	if len(d.tracks) > 1 && !d.tracks[1].data {
		return d.tracks[1].lba - 150
	}
	return -1
}

// Track1 presents the image's data track as a canonical raw byte stream of n sectors.
// If rebuild is set, each sector is rebuilt from its 2048 bytes of user data.
type Track1 struct {
	d       *Disc
	n       int64
	rebuild bool
}

func (t *Track1) ReadAt(p []byte, pos int64) (int, error) {
	var sec [S]byte
	n := 0
	for n < len(p) {
		cur := pos + int64(n)
		if cur >= t.n*S {
			return n, io.EOF
		}
		lba := cur / S
		if err := t.d.sector(lba, sec[:]); err != nil {
			return n, err
		}
		if t.rebuild {
			buildMode1(sec[:], lba)
		}
		n += copy(p[n:], sec[cur%S:])
	}
	return n, nil
}

package main

import (
	"bufio"
	"crypto/md5"
	_ "embed"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

//go:embed d1.xdelta
var patch1 []byte

//go:embed d2.xdelta
var patch2 []byte

//go:embed d3.xdelta
var patch3 []byte

const version = "1.0.3"
const outName = "Policenauts_KO"

type discInfo struct {
	n       int    // disc number
	sectors int64  // data track length (sectors) of the Japanese original
	rawMD5  string // Japanese original track 1 (2352 raw)
	normMD5 string // same, every sector rebuilt from its user data
	outMD5  string // patched track 1
	outSize int64
	patch   *[]byte
}

var discs = []discInfo{
	{1, 222933, "d78318eff2d44189f14dfcb3b4859333", normMD5_1, "f2729b2df2034eab2752f46ec3549394", 587054496, &patch1},
	{2, 238185, "657ecc922d2b0912476a387bd039ea2c", normMD5_2, "d4e55a1495603b059b4ff6d75dc59ff4", 622927200, &patch2},
	{3, 218339, "90c6a9161d47c1c0244adfee57f89323", normMD5_3, "402e5c711bcf3800ff07847e4986fd44", 576249408, &patch3},
}

const audioSectors = 2046 // track 2 incl. 2-second pregap in the reference image
const audioMD5 = "a066aba284de6868420a190155b2ee86"

var in = bufio.NewReader(os.Stdin)

func pauseExit(code int) {
	if os.Getenv("PNKO_NOPAUSE") == "" {
		fmt.Println()
		fmt.Print("Enter 키를 누르면 창이 닫힙니다.")
		in.ReadString('\n')
	}
	os.Exit(code)
}

func fail(format string, a ...interface{}) {
	fmt.Println()
	fmt.Println("[실패] " + fmt.Sprintf(format, a...))
	pauseExit(1)
}

func isOurs(name string) bool {
	return strings.HasPrefix(strings.ToLower(filepath.Base(name)), strings.ToLower(outName))
}

func dataSizeMatch(size int64) int64 {
	for _, di := range discs {
		if size == di.sectors*S {
			return S
		}
		if size == di.sectors*2048 {
			return 2048
		}
	}
	return 0
}

// candidates in a directory and its direct subfolders
func scanDir(dir string, depth int) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var cue, ccd, raw, sub []string
	for _, e := range ents {
		if isOurs(e.Name()) || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			if depth > 0 {
				sub = append(sub, p)
			}
			continue
		}
		switch strings.ToLower(filepath.Ext(e.Name())) {
		case ".cue":
			cue = append(cue, p)
		case ".ccd":
			ccd = append(ccd, p)
		case ".iso", ".bin", ".img":
			if st, err := e.Info(); err == nil && dataSizeMatch(st.Size()) != 0 {
				raw = append(raw, p)
			}
		}
	}
	sort.Strings(cue)
	sort.Strings(ccd)
	sort.Strings(raw)
	sort.Strings(sub)
	r := append(append(cue, ccd...), raw...)
	for _, s := range sub {
		r = append(r, scanDir(s, depth-1)...)
	}
	return r
}

func expand(p string) []string {
	st, err := os.Stat(p)
	if err != nil {
		return []string{p}
	}
	if st.IsDir() {
		return scanDir(p, 1)
	}
	if strings.ToLower(filepath.Ext(p)) == ".m3u" {
		raw, _ := os.ReadFile(p)
		var r []string
		for _, l := range strings.Split(string(raw), "\n") {
			l = strings.TrimSpace(strings.TrimPrefix(l, "\ufeff"))
			if l == "" || strings.HasPrefix(l, "#") {
				continue
			}
			if !filepath.IsAbs(l) {
				l = filepath.Join(filepath.Dir(p), l)
			}
			r = append(r, l)
		}
		return r
	}
	return []string{p}
}

func openAny(p string) (*Disc, error) {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".cue":
		return openCue(p)
	case ".ccd":
		return openCCD(p)
	case ".img":
		base := strings.TrimSuffix(p, filepath.Ext(p))
		for _, x := range []string{".ccd", ".CCD"} {
			if _, err := os.Stat(base + x); err == nil {
				return openCCD(base + x)
			}
		}
	}
	st, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	base := strings.TrimSuffix(p, filepath.Ext(p))
	for _, x := range []string{".cue", ".CUE"} {
		if _, err := os.Stat(base + x); err == nil {
			return openCue(base + x)
		}
	}
	if ss := dataSizeMatch(st.Size()); ss != 0 {
		return openRaw(p, ss)
	}
	return nil, fmt.Errorf("cue 또는 ccd 파일을 선택해 주세요 (트랙 정보가 필요합니다)")
}

// identify returns the index into discs, or -1.
func identify(d *Disc) int {
	if len(d.tracks) == 0 || !d.tracks[0].data {
		return -1
	}
	L := d.dataLen()
	best, bd := -1, int64(301)
	for i, di := range discs {
		x := L - di.sectors
		if x < 0 {
			x = -x
		}
		if x < bd {
			best, bd = i, x
		}
	}
	return best
}

type bar struct {
	label string
	total int64
	last  int
}

func (b *bar) set(n int64) {
	pct := int(n * 100 / b.total)
	if pct != b.last {
		b.last = pct
		fmt.Printf("\r  %s %3d%%", b.label, pct)
		if pct >= 100 {
			fmt.Println()
		}
	}
}

func md5Range(r io.ReaderAt, start, n int64, progress func(int64)) (string, error) {
	h := md5.New()
	buf := make([]byte, 4<<20)
	for done := int64(0); done < n; {
		k := n - done
		if k > int64(len(buf)) {
			k = int64(len(buf))
		}
		if _, err := r.ReadAt(buf[:k], start+done); err != nil && err != io.EOF {
			return "", err
		}
		h.Write(buf[:k])
		done += k
		if progress != nil {
			progress(done)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type hashFile struct {
	f *os.File
	h hash.Hash
	n int64
}

func (w *hashFile) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	w.h.Write(p[:n])
	w.n += int64(n)
	return n, err
}
func (w *hashFile) ReadAt(p []byte, off int64) (int, error) { return w.f.ReadAt(p, off) }

func fileName(n, t int) string {
	return fmt.Sprintf("%s (Disc %d) (Track %d).bin", outName, n, t)
}

func cueText(n int) string {
	return fmt.Sprintf("FILE \"%s\" BINARY\r\n  TRACK 01 MODE1/2352\r\n    INDEX 01 00:00:00\r\nFILE \"%s\" BINARY\r\n  TRACK 02 AUDIO\r\n    INDEX 00 00:00:00\r\n    INDEX 01 00:02:00\r\n", fileName(n, 1), fileName(n, 2))
}

// calcMode prints the normalized md5 of a Japanese original (developer use).
func calcMode(p string) {
	d, err := openAny(p)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	i := identify(d)
	if i < 0 {
		fmt.Println("unknown")
		os.Exit(1)
	}
	di := discs[i]
	raw, _ := md5Range(&Track1{d: d, n: di.sectors}, 0, di.sectors*S, nil)
	norm, _ := md5Range(&Track1{d: d, n: di.sectors, rebuild: true}, 0, di.sectors*S, nil)
	fmt.Printf("disc %d raw %s norm %s\n", di.n, raw, norm)
	os.Exit(0)
}

type job struct {
	d  *Disc
	di discInfo
	rb bool
}

func main() {
	consoleSetup()
	if len(os.Args) == 3 && os.Args[1] == "-calc" {
		calcMode(os.Args[2])
	}
	fmt.Println("========================================")
	fmt.Println(" 폴리스너츠 (Policenauts) 세가새턴")
	fmt.Println(" 한글패치 v" + version)
	fmt.Println(" 원본 한글패치: 라즈벤티님 (허락을 받아 개선)")
	fmt.Println("========================================")
	fmt.Println()

	var paths []string
	if len(os.Args) > 1 {
		args := os.Args[1:]
		all := true
		for _, a := range args {
			if _, err := os.Stat(a); err != nil {
				all = false
			}
		}
		if !all {
			args = []string{strings.Join(args, " ")}
		}
		for _, a := range args {
			paths = append(paths, expand(a)...)
		}
	} else {
		exe, _ := os.Executable()
		dirs := []string{filepath.Dir(exe)}
		if wd, err := os.Getwd(); err == nil && wd != dirs[0] {
			dirs = append(dirs, wd)
		}
		for _, d := range dirs {
			paths = append(paths, scanDir(d, 1)...)
		}
		if len(paths) == 0 {
			fmt.Println("일본판 폴리스너츠 원본 이미지(cue 파일 또는 그 폴더)를")
			fmt.Println("이 창으로 끌어다 놓고 Enter를 누르세요.")
			fmt.Println("(또는 이 프로그램을 원본 이미지와 같은 폴더에 두고 다시 실행하세요.)")
			fmt.Print("> ")
			s, _ := in.ReadString('\n')
			s = strings.TrimSpace(s)
			s = strings.Trim(s, "\"'")
			s = strings.ReplaceAll(s, "\\ ", " ")
			if s == "" {
				fail("파일이 지정되지 않았습니다.")
			}
			paths = expand(s)
		}
	}

	// open candidates, one per disc
	found := map[int]*Disc{}
	seen := map[string]bool{}
	for _, p := range paths {
		k := strings.ToLower(p)
		if a, err := filepath.Abs(p); err == nil {
			k = strings.ToLower(a)
		}
		if seen[k] || isOurs(p) {
			continue
		}
		seen[k] = true
		d, err := openAny(p)
		if err != nil {
			if len(paths) == 1 {
				fail("%s: %v", filepath.Base(p), err)
			}
			fmt.Printf("건너뜀: %s (%v)\n", filepath.Base(p), err)
			continue
		}
		i := identify(d)
		if i < 0 {
			fmt.Printf("건너뜀: %s (폴리스너츠 디스크가 아닌 것 같습니다)\n", filepath.Base(p))
			d.Close()
			continue
		}
		if _, ok := found[i]; ok {
			d.Close()
			continue
		}
		found[i] = d
	}
	if len(found) == 0 {
		fail("폴리스너츠 일본판 디스크 이미지를 찾지 못했습니다.")
	}
	var idx []int
	for i := range found {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		d := found[i]
		fmt.Printf("디스크 %d: %s (%s)\n", discs[i].n, filepath.Base(d.path), d.desc)
	}

	fmt.Println()
	fmt.Println("[1/3] 원본 확인 중...")
	var jobs []job
	for _, i := range idx {
		d, di := found[i], discs[i]
		t := &Track1{d: d, n: di.sectors}
		b := &bar{label: fmt.Sprintf("디스크 %d 데이터", di.n), total: di.sectors * S, last: -1}
		m, err := md5Range(t, 0, di.sectors*S, b.set)
		if err != nil {
			fail("읽기 오류: %v", err)
		}
		rb := false
		if m != di.rawMD5 {
			b2 := &bar{label: fmt.Sprintf("디스크 %d 섹터 맞추기", di.n), total: di.sectors * S, last: -1}
			m2, err := md5Range(&Track1{d: d, n: di.sectors, rebuild: true}, 0, di.sectors*S, b2.set)
			if err != nil {
				fail("읽기 오류: %v", err)
			}
			if m2 != di.normMD5 {
				fail("디스크 %d의 게임 데이터가 기준 원본과 다릅니다.\n       일본판 '폴리스너츠'(세가새턴) 원본 이미지가 맞는지 확인해 주세요.", di.n)
			}
			rb = true
			fmt.Printf("  디스크 %d: 섹터 머리·오류정정 부분만 달라서 기준 원본 모양으로 맞췄습니다.\n", di.n)
		} else {
			fmt.Printf("  디스크 %d: 기준 원본과 일치합니다.\n", di.n)
		}
		jobs = append(jobs, job{d, di, rb})
	}

	srcDir := filepath.Dir(found[idx[0]].path)
	// discs in separate folders (e.g. one folder per disc): use their common parent
	for _, i := range idx[1:] {
		dd := filepath.Dir(found[i].path)
		for !strings.HasPrefix(strings.ToLower(dd)+string(filepath.Separator), strings.ToLower(srcDir)+string(filepath.Separator)) {
			up := filepath.Dir(srcDir)
			if up == srcDir {
				break
			}
			srcDir = up
		}
	}
	outDir := filepath.Join(srcDir, outName)
	if o := os.Getenv("PNKO_OUT"); o != "" {
		outDir = o
	}
	if err := os.MkdirAll(outDir, 0755); err != nil {
		fail("폴더를 만들 수 없습니다: %v", err)
	}

	fmt.Println()
	fmt.Println("[2/3] 한글패치 적용 중...")
	type result struct {
		n         int
		t1, t2    string
		t2ok, rb  bool
		t2missing bool
	}
	var res []result
	for _, j := range jobs {
		di := j.di
		p1 := filepath.Join(outDir, fileName(di.n, 1))
		f, err := os.Create(p1)
		if err != nil {
			fail("파일을 만들 수 없습니다: %v", err)
		}
		w := &hashFile{f: f, h: md5.New()}
		b := &bar{label: fmt.Sprintf("디스크 %d 패치", di.n), total: di.outSize, last: -1}
		_, err = ApplyVCDIFF(*di.patch, &Track1{d: j.d, n: di.sectors, rebuild: j.rb}, w, true, b.set)
		f.Close()
		if err != nil {
			os.Remove(p1)
			fail("디스크 %d 패치 중 오류: %v", di.n, err)
		}
		got := hex.EncodeToString(w.h.Sum(nil))
		if got != di.outMD5 || w.n != di.outSize {
			os.Remove(p1)
			fail("디스크 %d 결과 해시가 다릅니다 (%s). 다시 시도해 주세요.", di.n, got)
		}
		// track 2: the user's own audio, copied as is (with 2-second pregap)
		r := result{n: di.n, t1: got, rb: j.rb}
		p2 := filepath.Join(outDir, fileName(di.n, 2))
		g, err := os.Create(p2)
		if err != nil {
			fail("파일을 만들 수 없습니다: %v", err)
		}
		h := md5.New()
		a0 := j.d.audioStart()
		na := int64(audioSectors)
		if a0 >= 0 {
			na = j.d.end() - a0
			if na < 150 {
				na = audioSectors
			}
		} else {
			r.t2missing = true
		}
		var sec [S]byte
		bw := bufio.NewWriterSize(io.MultiWriter(g, h), 1<<20)
		for k := int64(0); k < na; k++ {
			if a0 >= 0 {
				if err := j.d.sector(a0+k, sec[:]); err != nil {
					fail("읽기 오류: %v", err)
				}
			}
			bw.Write(sec[:])
		}
		bw.Flush()
		g.Close()
		r.t2 = hex.EncodeToString(h.Sum(nil))
		r.t2ok = r.t2 == audioMD5
		if err := os.WriteFile(filepath.Join(outDir, fmt.Sprintf("%s (Disc %d).cue", outName, di.n)), []byte(cueText(di.n)), 0644); err != nil {
			fail("cue 파일을 쓸 수 없습니다: %v", err)
		}
		res = append(res, r)
		j.d.Close()
	}
	// m3u lists every disc cue present in the output folder
	var m3u []string
	for n := 1; n <= 3; n++ {
		c := fmt.Sprintf("%s (Disc %d).cue", outName, n)
		if _, err := os.Stat(filepath.Join(outDir, c)); err == nil {
			m3u = append(m3u, c)
		}
	}
	os.WriteFile(filepath.Join(outDir, outName+".m3u"), []byte(strings.Join(m3u, "\r\n")+"\r\n"), 0644)

	fmt.Println()
	fmt.Println("[3/3] 결과 확인")
	for _, r := range res {
		fmt.Printf("  디스크 %d 데이터 MD5 %s (정상)\n", r.n, r.t1)
		switch {
		case r.t2missing:
			fmt.Printf("  디스크 %d 음악 트랙: 원본에 없어 무음으로 만들었습니다.\n", r.n)
		case r.t2ok:
			fmt.Printf("  디스크 %d 음악 트랙 MD5 %s (기준과 일치)\n", r.n, r.t2)
		default:
			fmt.Printf("  디스크 %d 음악 트랙: 원본 것을 그대로 썼습니다 (기준과 조금 다름, 게임에는 영향 없음)\n", r.n)
		}
	}
	missing := []string{}
	for n := 1; n <= 3; n++ {
		ok := false
		for _, c := range m3u {
			if strings.Contains(c, fmt.Sprintf("(Disc %d)", n)) {
				ok = true
			}
		}
		if !ok {
			missing = append(missing, fmt.Sprint(n))
		}
	}
	fmt.Println()
	fmt.Println("완료!")
	fmt.Println("  " + outDir)
	fmt.Println("  폴더의 " + outName + ".m3u 를 에뮬레이터에서 여세요.")
	if len(missing) > 0 {
		fmt.Println("  아직 패치하지 않은 디스크: " + strings.Join(missing, ", ") + " (그 디스크 이미지로 한 번 더 실행하세요)")
	}
	pauseExit(0)
}

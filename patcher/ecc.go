package main

// CD-ROM MODE1 sector rebuild: sync, header (MSF of lba+150), EDC, ECC P/Q.

var eccF, eccB [256]byte
var edcLUT [256]uint32

func init() {
	for i := 0; i < 256; i++ {
		j := (i << 1) ^ 0
		if i&0x80 != 0 {
			j ^= 0x11d
		}
		eccF[i] = byte(j)
		eccB[i^j] = byte(i)
		e := uint32(i)
		for k := 0; k < 8; k++ {
			if e&1 != 0 {
				e = (e >> 1) ^ 0xd8018001
			} else {
				e >>= 1
			}
		}
		edcLUT[i] = e
	}
}

func edc(b []byte) uint32 {
	var e uint32
	for _, c := range b {
		e = (e >> 8) ^ edcLUT[(e^uint32(c))&0xff]
	}
	return e
}

func eccBlock(src []byte, majorCount, minorCount, majorMult, minorInc int, dest []byte) {
	size := majorCount * minorCount
	for major := 0; major < majorCount; major++ {
		index := (major>>1)*majorMult + (major & 1)
		var a, b byte
		for minor := 0; minor < minorCount; minor++ {
			t := src[index]
			index += minorInc
			if index >= size {
				index -= size
			}
			a ^= t
			b ^= t
			a = eccF[a]
		}
		a = eccB[eccF[a]^b]
		dest[major] = a
		dest[major+majorCount] = a ^ b
	}
}

func bcd(v int64) byte { return byte((v/10)<<4 | v%10) }

// buildMode1 fills everything except the 2048 user data bytes at 16..2064.
func buildMode1(s []byte, lba int64) {
	s[0] = 0
	for i := 1; i < 11; i++ {
		s[i] = 0xff
	}
	s[11] = 0
	a := lba + 150
	s[12] = bcd(a / 4500)
	s[13] = bcd(a / 75 % 60)
	s[14] = bcd(a % 75)
	s[15] = 1
	e := edc(s[:0x810])
	s[0x810], s[0x811], s[0x812], s[0x813] = byte(e), byte(e>>8), byte(e>>16), byte(e>>24)
	for i := 0x814; i < 0x81c; i++ {
		s[i] = 0
	}
	eccBlock(s[0xc:], 86, 24, 2, 86, s[0x81c:])
	eccBlock(s[0xc:], 52, 43, 86, 88, s[0x8c8:])
}

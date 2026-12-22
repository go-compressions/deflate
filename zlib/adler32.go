package zlib

// Adler-32 (RFC 1950 section 8.2), as zlib's adler32.c computes it: the two
// sums are reduced modulo 65521 only every nmax bytes, the most that cannot
// overflow 32 bits.
const (
	mod  = 65521
	nmax = 5552
)

// update returns the Adler-32 of the data whose checksum is adler, followed by
// p. The checksum of no data is 1.
func update(adler uint32, p []byte) uint32 {
	s1, s2 := adler&0xffff, adler>>16
	for len(p) > 0 {
		q := p
		if len(q) > nmax {
			q = q[:nmax]
		}
		p = p[len(q):]
		for len(q) >= 8 {
			_ = q[7]
			s1 += uint32(q[0])
			s2 += s1
			s1 += uint32(q[1])
			s2 += s1
			s1 += uint32(q[2])
			s2 += s1
			s1 += uint32(q[3])
			s2 += s1
			s1 += uint32(q[4])
			s2 += s1
			s1 += uint32(q[5])
			s2 += s1
			s1 += uint32(q[6])
			s2 += s1
			s1 += uint32(q[7])
			s2 += s1
			q = q[8:]
		}
		for _, b := range q {
			s1 += uint32(b)
			s2 += s1
		}
		s1 %= mod
		s2 %= mod
	}
	return s2<<16 | s1
}

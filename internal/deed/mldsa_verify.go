package deed

import (
	"bytes"
	"crypto/mldsa"
	"crypto/sha3"
	"math/bits"
)

// FIPS 204 ML-DSA-65 constants and Montgomery field parameters (q = 2^23 - 2^13 + 1).
const (
	mldsaQ         = 8380417
	mldsaRR        = 2365951    // R^2 mod q, R = 2^32
	mldsaQNegInv   = 4236238847 // -q^-1 mod 2^32
	mldsaOne       = 4193792    // R mod q
	mldsaMinusOne  = 4186625    // (q - 1) * R mod q
	mldsaInv256    = 16382      // 256^-1 * R mod q
	mldsaN         = 256
	mldsaK         = 6
	mldsaL         = 5
	mldsaTau       = 49
	mldsaGamma1    = 1 << 19
	mldsaBeta      = mldsaTau * 4 // 196
	mldsaOmega     = 55
	mldsaCHLen     = 48 // lambda/4 = 192/4
	mldsaZPackSize = 20 * mldsaN / 8
)

// mldsaZetas holds zeta^BitRev8(k) mod q in the Montgomery domain (exact FIPS 204 table).
var mldsaZetas = [256]uint32{
	4193792, 25847, 5771523, 7861508, 237124, 7602457, 7504169, 466468,
	1826347, 2353451, 8021166, 6288512, 3119733, 5495562, 3111497, 2680103,
	2725464, 1024112, 7300517, 3585928, 7830929, 7260833, 2619752, 6271868,
	6262231, 4520680, 6980856, 5102745, 1757237, 8360995, 4010497, 280005,
	2706023, 95776, 3077325, 3530437, 6718724, 4788269, 5842901, 3915439,
	4519302, 5336701, 3574422, 5512770, 3539968, 8079950, 2348700, 7841118,
	6681150, 6736599, 3505694, 4558682, 3507263, 6239768, 6779997, 3699596,
	811944, 531354, 954230, 3881043, 3900724, 5823537, 2071892, 5582638,
	4450022, 6851714, 4702672, 5339162, 6927966, 3475950, 2176455, 6795196,
	7122806, 1939314, 4296819, 7380215, 5190273, 5223087, 4747489, 126922,
	3412210, 7396998, 2147896, 2715295, 5412772, 4686924, 7969390, 5903370,
	7709315, 7151892, 8357436, 7072248, 7998430, 1349076, 1852771, 6949987,
	5037034, 264944, 508951, 3097992, 44288, 7280319, 904516, 3958618,
	4656075, 8371839, 1653064, 5130689, 2389356, 8169440, 759969, 7063561,
	189548, 4827145, 3159746, 6529015, 5971092, 8202977, 1315589, 1341330,
	1285669, 6795489, 7567685, 6940675, 5361315, 4499357, 4751448, 3839961,
	2091667, 3407706, 2316500, 3817976, 5037939, 2244091, 5933984, 4817955,
	266997, 2434439, 7144689, 3513181, 4860065, 4621053, 7183191, 5187039,
	900702, 1859098, 909542, 819034, 495491, 6767243, 8337157, 7857917,
	7725090, 5257975, 2031748, 3207046, 4823422, 7855319, 7611795, 4784579,
	342297, 286988, 5942594, 4108315, 3437287, 5038140, 1735879, 203044,
	2842341, 2691481, 5790267, 1265009, 4055324, 1247620, 2486353, 1595974,
	4613401, 1250494, 2635921, 4832145, 5386378, 1869119, 1903435, 7329447,
	7047359, 1237275, 5062207, 6950192, 7929317, 1312455, 3306115, 6417775,
	7100756, 1917081, 5834105, 7005614, 1500165, 777191, 2235880, 3406031,
	7838005, 5548557, 6709241, 6533464, 5796124, 4656147, 594136, 4603424,
	6366809, 2432395, 2454455, 8215696, 1957272, 3369112, 185531, 7173032,
	5196991, 162844, 1616392, 3014001, 810149, 1652634, 4686184, 6581310,
	5341501, 3523897, 3866901, 269760, 2213111, 7404533, 1717735, 472078,
	7953734, 1723600, 6577327, 1910376, 6712985, 7276084, 8119771, 4546524,
	5441381, 6144432, 7959518, 6094090, 183443, 7403526, 1612842, 4834730,
	7826001, 3919660, 8332111, 7018208, 3937738, 1400424, 7534263, 1976782,
}

// mldsa65Pub caches the once-per-key FIPS 204 expansion (tr, matrix A in NTT domain, and
// -NTT(t1 * 2^d)) so verifying 100k deeds against the same public key performs zero SHAKE-128
// expansions and zero t1 forward NTTs at verify time.
type mldsa65Pub struct {
	tr       [64]byte
	aHat     [mldsaK][mldsaL][mldsaN]uint32
	negT1Hat [mldsaK][mldsaN]uint32
}

// parseMLDSA65Key validates raw against crypto/mldsa and pre-expands tr, Â and -NTT(t1 * 2^d).
func parseMLDSA65Key(raw []byte) (any, error) {
	if _, err := mldsa.NewPublicKey(mldsa.MLDSA65(), raw); err != nil {
		return nil, err
	}
	p := &mldsa65Pub{}
	var h sha3.SHAKE
	_, _ = h.Write(raw)
	_, _ = h.Read(p.tr[:])

	rho := raw[:32]
	g := sha3.NewSHAKE128()
	for r := range mldsaK {
		for s := range mldsaL {
			mldsaSampleNTT(g, rho, byte(s), byte(r), &p.aHat[r][s])
		}
	}

	pk := raw[32:]
	for r := range mldsaK {
		var t1Hat [mldsaN]uint32
		for i := 0; i < mldsaN; i += 4 {
			b0, b1, b2, b3, b4 := pk[0], pk[1], pk[2], pk[3], pk[4]
			c0 := uint32(b0) | uint32(b1&0x03)<<8
			c1 := uint32(b1>>2) | uint32(b2&0x0f)<<6
			c2 := uint32(b2>>4) | uint32(b3&0x3f)<<4
			c3 := uint32(b3>>6) | uint32(b4)<<2
			t1Hat[i+0] = mldsaMontMul(c0<<13, mldsaRR)
			t1Hat[i+1] = mldsaMontMul(c1<<13, mldsaRR)
			t1Hat[i+2] = mldsaMontMul(c2<<13, mldsaRR)
			t1Hat[i+3] = mldsaMontMul(c3<<13, mldsaRR)
			pk = pk[5:]
		}
		mldsaNTT(&t1Hat)
		for i := range mldsaN {
			v := t1Hat[i]
			if v != 0 {
				v = mldsaQ - v
			}
			p.negT1Hat[r][i] = v
		}
	}
	return p, nil
}

func verifyMLDSA65Key(pub any, msg, sig []byte) bool {
	return pub.(*mldsa65Pub).verify(msg, sig)
}

func (p *mldsa65Pub) verify(msg, sig []byte) bool {
	if len(sig) != mldsa.MLDSA65SignatureSize {
		return false
	}
	ch := sig[:mldsaCHLen]
	var h [mldsaK][mldsaN]byte
	if !mldsaHintDecode(sig[mldsaCHLen+mldsaL*mldsaZPackSize:], &h) {
		return false
	}

	var zHat [mldsaL][mldsaN]uint32
	zRaw := sig[mldsaCHLen:]
	for j := range mldsaL {
		if !mldsaUnpackCheckZ(zRaw[:mldsaZPackSize], &zHat[j]) {
			return false
		}
		zRaw = zRaw[mldsaZPackSize:]
	}
	for j := range mldsaL {
		mldsaNTT(&zHat[j])
	}

	var mu [64]byte
	var shake sha3.SHAKE
	_, _ = shake.Write(p.tr[:])
	_, _ = shake.Write([]byte{0, 0})
	_, _ = shake.Write(msg)
	_, _ = shake.Read(mu[:])

	var c [mldsaN]uint32
	mldsaSampleInBall(&shake, ch, &c)
	mldsaNTT(&c)

	shake.Reset()
	_, _ = shake.Write(mu[:])

	var w1Row [mldsaN / 2]byte
	for i := range mldsaK {
		var wHat [mldsaN]uint32
		a0 := &p.aHat[i][0]
		a1 := &p.aHat[i][1]
		a2 := &p.aHat[i][2]
		a3 := &p.aHat[i][3]
		a4 := &p.aHat[i][4]
		negT := &p.negT1Hat[i]
		z0, z1, z2, z3, z4 := &zHat[0], &zHat[1], &zHat[2], &zHat[3], &zHat[4]
		for k := range mldsaN {
			sum := uint64(a0[k])*uint64(z0[k]) +
				uint64(a1[k])*uint64(z1[k]) +
				uint64(a2[k])*uint64(z2[k]) +
				uint64(a3[k])*uint64(z3[k]) +
				uint64(a4[k])*uint64(z4[k]) +
				uint64(c[k])*uint64(negT[k])
			wHat[k] = mldsaMontReduce(sum)
		}
		mldsaInverseNTT(&wHat)

		hi := &h[i]
		for k := 0; k < mldsaN; k += 2 {
			r0 := mldsaUseHint32(wHat[k], hi[k])
			r1 := mldsaUseHint32(wHat[k+1], hi[k+1])
			w1Row[k/2] = r0 | (r1 << 4)
		}
		_, _ = shake.Write(w1Row[:])
	}

	var gotCH [mldsaCHLen]byte
	_, _ = shake.Read(gotCH[:])
	return bytes.Equal(ch, gotCH[:])
}

func mldsaReduceOnce(a uint32) uint32 {
	x, b := bits.Sub32(a, mldsaQ, 0)
	return x + b*mldsaQ
}

func mldsaAdd(a, b uint32) uint32 {
	return mldsaReduceOnce(a + b)
}

func mldsaSub(a, b uint32) uint32 {
	return mldsaReduceOnce(a - b + mldsaQ)
}

func mldsaMontReduce(x uint64) uint32 {
	t := uint32(x) * mldsaQNegInv
	u := (x + uint64(t)*mldsaQ) >> 32
	return mldsaReduceOnce(uint32(u))
}

func mldsaMontMul(a, b uint32) uint32 {
	return mldsaMontReduce(uint64(a) * uint64(b))
}

func mldsaMontMulSub(a, b, c uint32) uint32 {
	return mldsaMontReduce(uint64(a) * uint64(b-c+mldsaQ))
}

func mldsaFromMont(a uint32) uint32 {
	return mldsaMontReduce(uint64(a))
}

func mldsaNTT(f *[mldsaN]uint32) {
	var m uint8
	for step := 128; step >= 8; step /= 2 {
		for start := 0; start < 256; start += 2 * step {
			m++
			zeta := mldsaZetas[m]
			lo, hi := f[start:start+step], f[start+step:start+2*step]
			for j := 0; j < step; j += 2 {
				t := mldsaMontMul(zeta, hi[j])
				hi[j] = mldsaSub(lo[j], t)
				lo[j] = mldsaAdd(lo[j], t)

				t = mldsaMontMul(zeta, hi[j+1])
				hi[j+1] = mldsaSub(lo[j+1], t)
				lo[j+1] = mldsaAdd(lo[j+1], t)
			}
		}
	}
	for start := 0; start < 256; start += 8 {
		m++
		zeta := mldsaZetas[m]
		for k := range 4 {
			t := mldsaMontMul(zeta, f[start+4+k])
			f[start+4+k] = mldsaSub(f[start+k], t)
			f[start+k] = mldsaAdd(f[start+k], t)
		}
	}
	for start := 0; start < 256; start += 4 {
		m++
		zeta := mldsaZetas[m]
		t0 := mldsaMontMul(zeta, f[start+2])
		f[start+2] = mldsaSub(f[start], t0)
		f[start] = mldsaAdd(f[start], t0)

		t1 := mldsaMontMul(zeta, f[start+3])
		f[start+3] = mldsaSub(f[start+1], t1)
		f[start+1] = mldsaAdd(f[start+1], t1)
	}
	for start := 0; start < 256; start += 2 {
		m++
		zeta := mldsaZetas[m]
		t := mldsaMontMul(zeta, f[start+1])
		f[start+1] = mldsaSub(f[start], t)
		f[start] = mldsaAdd(f[start], t)
	}
}

func mldsaInverseNTT(f *[mldsaN]uint32) {
	var m uint8 = 255
	for start := 0; start < 256; start += 2 {
		zeta := mldsaZetas[m]
		m--
		t := f[start]
		f[start] = mldsaAdd(t, f[start+1])
		f[start+1] = mldsaMontMulSub(zeta, f[start+1], t)
	}
	for start := 0; start < 256; start += 4 {
		zeta := mldsaZetas[m]
		m--
		t := f[start]
		f[start] = mldsaAdd(t, f[start+2])
		f[start+2] = mldsaMontMulSub(zeta, f[start+2], t)

		t = f[start+1]
		f[start+1] = mldsaAdd(t, f[start+3])
		f[start+3] = mldsaMontMulSub(zeta, f[start+3], t)
	}
	for start := 0; start < 256; start += 8 {
		zeta := mldsaZetas[m]
		m--
		for k := range 4 {
			t := f[start+k]
			f[start+k] = mldsaAdd(t, f[start+4+k])
			f[start+4+k] = mldsaMontMulSub(zeta, f[start+4+k], t)
		}
	}
	for step := 8; step < 256; step *= 2 {
		for start := 0; start < 256; start += 2 * step {
			zeta := mldsaZetas[m]
			m--
			lo, hi := f[start:start+step], f[start+step:start+2*step]
			for j := 0; j < step; j += 2 {
				t := lo[j]
				lo[j] = mldsaAdd(t, hi[j])
				hi[j] = mldsaMontMulSub(zeta, hi[j], t)

				t = lo[j+1]
				lo[j+1] = mldsaAdd(t, hi[j+1])
				hi[j+1] = mldsaMontMulSub(zeta, hi[j+1], t)
			}
		}
	}
	for i := range mldsaN {
		f[i] = mldsaMontMul(f[i], mldsaInv256)
	}
}

func mldsaSampleNTT(g *sha3.SHAKE, rho []byte, s, r byte, out *[mldsaN]uint32) {
	g.Reset()
	_, _ = g.Write(rho)
	_, _ = g.Write([]byte{s, r})
	var buf [168]byte
	off := len(buf)
	for j := 0; j < mldsaN; {
		if off >= len(buf) {
			_, _ = g.Read(buf[:])
			off = 0
		}
		v := (uint32(buf[off]) | uint32(buf[off+1])<<8 | uint32(buf[off+2])<<16) & 0x7fffff
		off += 3
		if v >= mldsaQ {
			continue
		}
		out[j] = mldsaMontMul(v, mldsaRR)
		j++
	}
}

func mldsaSampleInBall(h *sha3.SHAKE, ch []byte, c *[mldsaN]uint32) {
	h.Reset()
	_, _ = h.Write(ch)
	var buf [136]byte
	_, _ = h.Read(buf[:])
	pos := 8
	for i := mldsaN - mldsaTau; i < mldsaN; i++ {
		var j byte
		for {
			if pos >= len(buf) {
				_, _ = h.Read(buf[:])
				pos = 0
			}
			j = buf[pos]
			pos++
			if j <= byte(i) {
				break
			}
		}
		c[i] = c[j]
		bitIdx := i + mldsaTau - mldsaN
		if (buf[bitIdx/8]>>(bitIdx%8))&1 == 0 {
			c[j] = mldsaOne
		} else {
			c[j] = mldsaMinusOne
		}
	}
}

func mldsaUnpackCheckZ(v []byte, out *[mldsaN]uint32) bool {
	const (
		mask20 = (1 << 20) - 1
		lo     = mldsaBeta
		hi     = 2*mldsaGamma1 - mldsaBeta
	)
	for i := 0; i < mldsaN; i += 2 {
		w0 := (uint32(v[0]) | uint32(v[1])<<8 | uint32(v[2])<<16) & mask20
		w1 := (uint32(v[2])>>4 | uint32(v[3])<<4 | uint32(v[4])<<12) & mask20
		if w0 <= lo || w0 >= hi || w1 <= lo || w1 >= hi {
			return false
		}
		out[i] = mldsaMontMul(mldsaGamma1-w0+mldsaQ, mldsaRR)
		out[i+1] = mldsaMontMul(mldsaGamma1-w1+mldsaQ, mldsaRR)
		v = v[5:]
	}
	return true
}

func mldsaHintDecode(y []byte, h *[mldsaK][mldsaN]byte) bool {
	if len(y) != mldsaOmega+mldsaK {
		return false
	}
	var idx byte
	for i := range mldsaK {
		limit := y[mldsaOmega+i]
		if limit < idx || limit > mldsaOmega {
			return false
		}
		first := idx
		for idx < limit {
			if idx > first && y[idx-1] >= y[idx] {
				return false
			}
			h[i][y[idx]] = 1
			idx++
		}
	}
	for i := idx; i < mldsaOmega; i++ {
		if y[i] != 0 {
			return false
		}
	}
	return true
}

func mldsaUseHint32(r uint32, hint byte) byte {
	const m = 16
	x := mldsaFromMont(r)
	r1 := ((x + 127) >> 7)
	r1 = ((r1*1025 + (1 << 21)) >> 22) & 0x0f
	r0 := int32(x) - int32(r1)*2*(mldsaQ-1)/32
	if r0 > mldsaQ/2 {
		r0 -= mldsaQ
	}
	if hint == 1 {
		if r0 > 0 {
			return byte((r1 + 1) % m)
		}
		return byte((r1 - 1) & 0x0f)
	}
	return byte(r1)
}

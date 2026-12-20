package aec

import (
	"math"
	"math/bits"
)

// fft is an in-place radix-2 complex FFT of a fixed power-of-two size.
type fft struct {
	n    int
	rev  []int
	cos  []float64
	sin  []float64
	logN int
}

func newFFT(n int) *fft {
	if n&(n-1) != 0 {
		panic("fft size must be a power of two")
	}
	f := &fft{n: n, rev: make([]int, n), cos: make([]float64, n/2), sin: make([]float64, n/2)}
	f.logN = bits.TrailingZeros(uint(n))
	for i := 0; i < n; i++ {
		f.rev[i] = int(bits.Reverse(uint(i)) >> (bits.UintSize - f.logN))
	}
	for i := 0; i < n/2; i++ {
		a := -2 * math.Pi * float64(i) / float64(n)
		f.cos[i], f.sin[i] = math.Cos(a), math.Sin(a)
	}
	return f
}

// transform runs the forward (inverse=false) or inverse FFT on re/im in place.
// The inverse is scaled by 1/n.
func (f *fft) transform(re, im []float64, inverse bool) {
	n := f.n
	for i := 0; i < n; i++ {
		j := f.rev[i]
		if i < j {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}
	sign := 1.0
	if inverse {
		sign = -1
	}
	for size := 2; size <= n; size <<= 1 {
		half := size >> 1
		step := n / size
		for start := 0; start < n; start += size {
			for k := 0; k < half; k++ {
				wr, wi := f.cos[k*step], sign*f.sin[k*step]
				a, b := start+k, start+k+half
				tr := wr*re[b] - wi*im[b]
				ti := wr*im[b] + wi*re[b]
				re[b], im[b] = re[a]-tr, im[a]-ti
				re[a], im[a] = re[a]+tr, im[a]+ti
			}
		}
	}
	if inverse {
		s := 1 / float64(n)
		for i := 0; i < n; i++ {
			re[i] *= s
			im[i] *= s
		}
	}
}

// Package aec is a pure-Go acoustic echo canceller: a partitioned-block
// frequency-domain adaptive filter (PBFDAF / MDF, as in Speex's mdf.c) that
// subtracts the speaker's own playback (the device's reference channel) from
// the microphone signal.
//
// Step size is normalised per frequency bin by the far-end power and scaled by
// a Valin-style estimate of how much of the residual is still echo
// (echo-estimate power / residual power), which slows adaptation during
// double talk instead of letting near-end speech wreck the filter.
package aec

import "math"

// Canceller processes 16-bit mono mic + reference streams.
type Canceller struct {
	n, p int // block size, partitions
	f    *fft

	// far-end spectra history, X[p] = spectrum of block k-p (2N bins, complex)
	xr, xi [][]float64
	// filter partitions
	wr, wi [][]float64
	sxx    []float64 // smoothed far-end power per bin

	xprev []float64 // previous N far-end samples
	tmpR  []float64
	tmpI  []float64
	eR    []float64
	eI    []float64

	// streaming FIFOs (Process accepts any length)
	inMic, inRef []float64
	out          []int16

	pyy, pee, pdd float64
	adapted       int
	rot           int
	Mu            float64

	// Stats for diagnostics: smoothed mic power and residual power.
	MicPow, OutPow float64
}

// New creates a canceller with block size n (power of two) and p partitions;
// the echo tail covered is n*p samples. New(128, 16) covers 128 ms at 16 kHz.
func New(n, p int) *Canceller {
	c := &Canceller{n: n, p: p, f: newFFT(2 * n), Mu: 0.5}
	alloc := func() [][]float64 {
		s := make([][]float64, p)
		for i := range s {
			s[i] = make([]float64, 2*n)
		}
		return s
	}
	c.xr, c.xi, c.wr, c.wi = alloc(), alloc(), alloc(), alloc()
	c.sxx = make([]float64, 2*n)
	c.xprev = make([]float64, n)
	c.tmpR, c.tmpI = make([]float64, 2*n), make([]float64, 2*n)
	c.eR, c.eI = make([]float64, 2*n), make([]float64, 2*n)
	c.out = make([]int16, n)
	return c
}

// Latency is the delay in samples between input and output.
func (c *Canceller) Latency() int { return c.n }

// Process cancels echo: out[i] corresponds to mic[i-Latency()]. All slices have equal length.
func (c *Canceller) Process(mic, ref []int16, out []int16) {
	for i := range mic {
		c.inMic = append(c.inMic, float64(mic[i])/32768)
		c.inRef = append(c.inRef, float64(ref[i])/32768)
	}
	for len(c.inMic) >= c.n {
		c.block(c.inMic[:c.n], c.inRef[:c.n])
		c.inMic = c.inMic[c.n:]
		c.inRef = c.inRef[c.n:]
	}
	// compact
	c.inMic = append([]float64(nil), c.inMic...)
	c.inRef = append([]float64(nil), c.inRef...)
	// c.out was primed with n zeros, so it always holds at least len(out) samples
	copy(out, c.out[:len(out)])
	c.out = append(c.out[:0:0], c.out[len(out):]...)
}

func (c *Canceller) block(d, x []float64) {
	n, p := c.n, c.p
	// rotate history: X[p-1] <- X[p-2] ... X[1] <- X[0]
	lr, li := c.xr[p-1], c.xi[p-1]
	copy(c.xr[1:], c.xr[:p-1])
	copy(c.xi[1:], c.xi[:p-1])
	c.xr[0], c.xi[0] = lr, li
	X0r, X0i := c.xr[0], c.xi[0]
	copy(X0r[:n], c.xprev)
	copy(X0r[n:], x)
	for i := range X0i {
		X0i[i] = 0
	}
	copy(c.xprev, x)
	c.f.transform(X0r, X0i, false)

	// echo estimate Y = sum W[p] X[p]
	yR, yI := c.tmpR, c.tmpI
	for k := range yR {
		yR[k], yI[k] = 0, 0
	}
	for j := 0; j < p; j++ {
		wr, wi, xr, xi := c.wr[j], c.wi[j], c.xr[j], c.xi[j]
		for k := 0; k < 2*n; k++ {
			yR[k] += wr[k]*xr[k] - wi[k]*xi[k]
			yI[k] += wr[k]*xi[k] + wi[k]*xr[k]
		}
	}
	c.f.transform(yR, yI, true)

	// error e = d - y (second half of the IFFT is the linear-convolution part)
	var eyy, eee, edd, exx float64
	for i := 0; i < n; i++ {
		y := yR[n+i]
		e := d[i] - y
		c.eR[i], c.eI[i] = 0, 0
		c.eR[n+i], c.eI[n+i] = e, 0
		eyy += y * y
		eee += e * e
		edd += d[i] * d[i]
		exx += x[i] * x[i]
		c.out = append(c.out, toI16(e))
	}
	const a = 0.1
	c.pyy = (1-a)*c.pyy + a*eyy
	c.pee = (1-a)*c.pee + a*eee
	c.pdd = (1-a)*c.pdd + a*edd
	c.MicPow = c.pdd / float64(n)
	c.OutPow = c.pee / float64(n)

	// far-end power per bin
	var mean float64
	for k := 0; k < 2*n; k++ {
		pw := X0r[k]*X0r[k] + X0i[k]*X0i[k]
		c.sxx[k] = 0.85*c.sxx[k] + 0.15*pw
		mean += c.sxx[k]
	}
	mean /= float64(2 * n)

	// no far-end signal: nothing to learn
	if exx/float64(n) < 1e-8 {
		return
	}
	mu := c.Mu
	if c.adapted > 16000 { // after ~1 s of far-end activity, scale by echo share of the residual
		r := c.pyy / (c.pee + 1e-10)
		if r > 1 {
			r = 1
		}
		if r < 0.03 {
			r = 0.03
		}
		mu *= r
	}
	c.adapted += n

	c.f.transform(c.eR, c.eI, false)
	delta := 1e-3*mean + 1e-9
	c.rot = (c.rot + 1) % p
	for j := 0; j < p; j++ {
		wr, wi, xr, xi := c.wr[j], c.wi[j], c.xr[j], c.xi[j]
		for k := 0; k < 2*n; k++ {
			g := mu / (float64(p)*c.sxx[k] + delta)
			// conj(X) * E
			gr := xr[k]*c.eR[k] + xi[k]*c.eI[k]
			gi := xr[k]*c.eI[k] - xi[k]*c.eR[k]
			wr[k] += g * gr
			wi[k] += g * gi
		}
		if j == 0 || j == c.rot {
			c.constrain(j)
		}
	}
}

// constrain keeps partition j a causal N-tap filter (zero its wrap-around half).
func (c *Canceller) constrain(j int) {
	n := c.n
	wr, wi := c.wr[j], c.wi[j]
	c.f.transform(wr, wi, true)
	for i := n; i < 2*n; i++ {
		wr[i], wi[i] = 0, 0
	}
	for i := 0; i < n; i++ {
		wi[i] = 0
	}
	c.f.transform(wr, wi, false)
}

// ERLE returns the current smoothed echo return loss enhancement in dB (mic power / output power).
func (c *Canceller) ERLE() float64 {
	if c.pee <= 0 || c.pdd <= 0 {
		return 0
	}
	return 10 * math.Log10(c.pdd/c.pee)
}

func toI16(v float64) int16 {
	v *= 32768
	if v > 32767 {
		return 32767
	}
	if v < -32768 {
		return -32768
	}
	return int16(math.Round(v))
}

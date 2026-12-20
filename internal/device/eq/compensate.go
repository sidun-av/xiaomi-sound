package eq

import "math"

// caps Eq10 is a parallel bank of overlapping band-pass filters: raising band j by G dB changes the
// response at its own centre by only about 70 % of that in dB (+6 dB -> +4.2 dB, -6 dB -> -3.2 dB)
// and leaks into the neighbouring bands (+1.5 dB one octave away). The model that fits the
// measurements on the real device (docs/device-notes.md, "Equaliser") is linear in amplitude:
//
//	|H(f_i)| = 1 + sum_j (g_j - 1) * modelC[i][j],   g_j = 10^(raw_j/20)
//
// with modelC measured by playing white noise through the chain with +/-6 dB on one band at a time.
// Compensate inverts it (Tikhonov-regularised so a single narrow boost does not turn into a
// ringing +11/-9/+11 pattern) so that the response at the band centres matches what the user asked.
//
// Limits that remain: a lone cut cannot go deeper than about -8 dB at its centre and a lone
// boost needs a raw gain well above the requested one (+8 dB asks for about +11 dB).

// modelC[i][j]: amplitude response at the centre of band i per unit (g_j - 1).
var modelC = [Bands][Bands]float64{
	{0.5489, 0.2637, 0.1012, 0.0435, 0.0204, 0.0099, 0.0048, 0.0023, 0.0012, 0.0010},
	{0.0901, 0.6014, 0.2136, 0.0629, 0.0237, 0.0101, 0.0046, 0.0021, 0.0010, 0.0009},
	{0.0155, 0.1244, 0.6226, 0.1798, 0.0459, 0.0148, 0.0055, 0.0023, 0.0010, 0.0008},
	{0.0036, 0.0243, 0.1436, 0.6161, 0.1689, 0.0393, 0.0113, 0.0037, 0.0014, 0.0010},
	{0.0007, 0.0053, 0.0277, 0.1453, 0.6161, 0.1665, 0.0365, 0.0097, 0.0031, 0.0020},
	{0.0000, 0.0011, 0.0061, 0.0287, 0.1495, 0.6156, 0.1614, 0.0350, 0.0099, 0.0059},
	{0.0000, 0.0003, 0.0016, 0.0069, 0.0300, 0.1495, 0.6096, 0.1597, 0.0365, 0.0196},
	{0.0000, 0.0001, 0.0006, 0.0022, 0.0081, 0.0320, 0.1516, 0.5916, 0.1580, 0.0699},
	{0.0001, 0.0003, 0.0008, 0.0018, 0.0045, 0.0120, 0.0376, 0.1538, 0.5641, 0.2355},
	{0.0001, 0.0004, 0.0009, 0.0019, 0.0041, 0.0088, 0.0194, 0.0475, 0.1638, 0.7463},
}

// modelInv = (C^T C + 0.01 I)^-1 C^T.
var modelInv = [Bands][Bands]float64{
	{1.8717, -0.7786, -0.0317, -0.0379, -0.0169, -0.0083, -0.0041, -0.0020, -0.0010, -0.0007},
	{-0.2459, 1.8209, -0.5552, -0.0064, -0.0162, -0.0067, -0.0033, -0.0016, -0.0008, -0.0006},
	{0.0005, -0.3181, 1.7626, -0.4569, 0.0044, -0.0080, -0.0029, -0.0014, -0.0007, -0.0005},
	{-0.0002, 0.0036, -0.3655, 1.7726, -0.4357, 0.0109, -0.0053, -0.0015, -0.0007, -0.0005},
	{0.0004, -0.0009, 0.0083, -0.3745, 1.7703, -0.4323, 0.0120, -0.0037, -0.0008, -0.0005},
	{0.0005, 0.0001, -0.0010, 0.0095, -0.3862, 1.7712, -0.4228, 0.0122, -0.0038, -0.0016},
	{0.0002, 0.0000, -0.0003, -0.0019, 0.0094, -0.3888, 1.7891, -0.4335, 0.0091, -0.0058},
	{0.0001, -0.0000, -0.0001, -0.0006, -0.0025, 0.0080, -0.4060, 1.8509, -0.4527, -0.0221},
	{-0.0001, -0.0002, -0.0006, -0.0012, -0.0028, -0.0070, 0.0022, -0.4372, 1.9745, -0.5597},
	{-0.0002, -0.0004, -0.0008, -0.0017, -0.0035, -0.0073, -0.0159, -0.0137, -0.3809, 1.4314},
}

const (
	rawMinDB = -24.0 // raw band gain limits written to the plugin (it accepts -48..+24)
	rawMaxDB = 15.0
)

// Compensate converts the response the user asked for (dB at each band centre) into the raw band
// gains to write into the plugin file.
func Compensate(user [Bands]float64) [Bands]float64 {
	var a [Bands]float64
	for i, d := range user {
		a[i] = math.Pow(10, d/20) - 1
	}
	var raw [Bands]float64
	for j := 0; j < Bands; j++ {
		x := 0.0
		for i := 0; i < Bands; i++ {
			x += modelInv[j][i] * a[i]
		}
		g := math.Max(1+x, math.Pow(10, rawMinDB/20))
		raw[j] = math.Min(math.Max(20*math.Log10(g), rawMinDB), rawMaxDB)
	}
	return raw
}

// Response predicts the dB response at the band centres for raw plugin gains.
func Response(raw [Bands]float64) [Bands]float64 {
	var out [Bands]float64
	for i := 0; i < Bands; i++ {
		h := 1.0
		for j := 0; j < Bands; j++ {
			h += (math.Pow(10, raw[j]/20) - 1) * modelC[i][j]
		}
		out[i] = 20 * math.Log10(math.Max(math.Abs(h), 1e-6))
	}
	return out
}

// PeakBoost is the largest predicted boost (dB, >= 0) of the raw gains: the headroom the pre-amp
// has to give up so a full-scale signal does not clip.
func PeakBoost(raw [Bands]float64) float64 {
	peak := 0.0
	for _, d := range Response(raw) {
		peak = math.Max(peak, d)
	}
	return peak
}

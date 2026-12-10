package kpi

import "math"

// E-model (ITU-T G.107, 06/2015) simplified to the inputs available here.
// Defaults for all parameters not measured (room noise, sidetone, ...) are
// the G.107 Table 3 defaults, which make Ro - Is = 93.2 (R0 = 94.77 minus
// Is = 1.43, rounded; we use 93.2 as in G.107 Appendix / common practice).
//
// Codec: G.711 (PCMA / PCMU): Ie = 0, Bpl = 4.3 without PLC, 25.1 with PLC
// (G.113 Appendix I). FreeSWITCH applies PLC on G.711 when the jitter buffer
// is active; we use Bpl = 25.1 by default and document the choice.

// Codec parameters.
type Codec struct {
	Ie  float64 // equipment impairment
	Bpl float64 // packet-loss robustness
}

// Codecs supported for MOS computation.
var Codecs = map[string]Codec{
	"PCMA": {Ie: 0, Bpl: 25.1},
	"PCMU": {Ie: 0, Bpl: 25.1},
}

// R0MinusIs is the default basic signal-to-noise ratio minus simultaneous impairment.
const R0MinusIs = 93.2

// Id returns the delay impairment for a one-way mouth-to-ear delay Ta in ms
// (G.107 simplified form, valid with default echo parameters):
// Id = 0.024 Ta + 0.11 (Ta - 177.3) H(Ta - 177.3).
func Id(taMs float64) float64 {
	id := 0.024 * taMs
	if taMs > 177.3 {
		id += 0.11 * (taMs - 177.3)
	}
	return id
}

// IeEff returns the effective equipment impairment (G.107 eq. 7-29):
// Ie,eff = Ie + (95 - Ie) * Ppl / (Ppl/BurstR + Bpl), Ppl in percent.
// BurstR = 1 for random loss; values < 1 are clamped to 1.
func IeEff(c Codec, pplPercent, burstR float64) float64 {
	if burstR < 1 {
		burstR = 1
	}
	if pplPercent <= 0 {
		return c.Ie
	}
	return c.Ie + (95-c.Ie)*pplPercent/(pplPercent/burstR+c.Bpl)
}

// RFactor computes R = (Ro - Is) - Id - Ie,eff + A with A = 0.
func RFactor(c Codec, pplPercent, burstR, delayMs float64) float64 {
	return R0MinusIs - Id(delayMs) - IeEff(c, pplPercent, burstR)
}

// MOS maps R to MOS-CQE (G.107 Annex B).
func MOS(r float64) float64 {
	switch {
	case r <= 0:
		return 1
	case r >= 100:
		return 4.5
	}
	m := 1 + 0.035*r + r*(r-60)*(100-r)*7e-6
	return math.Max(1, math.Min(4.5, m))
}

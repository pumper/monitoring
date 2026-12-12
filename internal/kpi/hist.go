package kpi

import (
	"math"
	"sort"
)

// DelayBucketsMs are fixed upper bounds (ms) for delay histograms. Fixed
// buckets make histograms mergeable across slots and gateways.
var DelayBucketsMs = []float64{1, 2, 5, 10, 20, 50, 100, 200, 300, 500, 750, 1000, 1500, 2000, 3000, 5000, 7500,
	10000, 15000, 20000, 30000, 60000, 120000}

// DurationBucketsS are upper bounds (s) for holding-time histograms.
var DurationBucketsS = []float64{1, 5, 10, 20, 30, 60, 90, 120, 180, 300, 600, 900, 1800, 3600, 7200}

// JitterBucketsMs are upper bounds (ms) for jitter histograms. The value is the
// root of FreeSWITCH's interarrival variance, which is in ms^2 (switch_rtp.c:
// current_time = switch_micro_time_now()/1000, variance = mean squared
// deviation of arrival spacing), so the root is an RMS jitter in ms.
var JitterBucketsMs = []float64{1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000}

// MOSBuckets are upper bounds for MOS histograms.
var MOSBuckets = []float64{1.5, 2, 2.5, 3, 3.25, 3.5, 3.75, 4, 4.1, 4.2, 4.3, 4.4, 4.5}

// Hist is a fixed-bucket histogram; Counts has len(bounds)+1 entries (last = +Inf).
type Hist struct {
	Counts []int64  `json:"c"`
	Sum    float64  `json:"s"`
	N      int64    `json:"n"`
	Min    *float64 `json:"min"`
	Max    *float64 `json:"max"`
}

// NewHist returns an empty histogram for the given bounds.
func NewHist(bounds []float64) *Hist { return &Hist{Counts: make([]int64, len(bounds)+1)} }

// Observe adds a value.
func (h *Hist) Observe(bounds []float64, v float64) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return
	}
	i := sort.SearchFloat64s(bounds, v) // first bound >= v
	h.Counts[i]++
	h.Sum += v
	h.N++
	if h.Min == nil || v < *h.Min {
		h.Min = ptr(v)
	}
	if h.Max == nil || v > *h.Max {
		h.Max = ptr(v)
	}
}

func ptr(v float64) *float64 { return &v }

// Merge adds o into h.
func (h *Hist) Merge(o *Hist) {
	if o == nil {
		return
	}
	if len(h.Counts) < len(o.Counts) {
		n := make([]int64, len(o.Counts))
		copy(n, h.Counts)
		h.Counts = n
	}
	for i, c := range o.Counts {
		h.Counts[i] += c
	}
	h.Sum += o.Sum
	h.N += o.N
	if o.Min != nil && (h.Min == nil || *o.Min < *h.Min) {
		h.Min = ptr(*o.Min)
	}
	if o.Max != nil && (h.Max == nil || *o.Max > *h.Max) {
		h.Max = ptr(*o.Max)
	}
}

// Quantile estimates the q-quantile by linear interpolation inside the bucket
// (lower edge = previous bound or observed min; upper = bound or observed max).
// Returns nil when empty.
func (h *Hist) Quantile(bounds []float64, q float64) *float64 {
	if h == nil || h.N == 0 {
		return nil
	}
	rank := q * float64(h.N)
	var cum float64
	for i, c := range h.Counts {
		if c == 0 {
			continue
		}
		if cum+float64(c) >= rank {
			lo := *h.Min
			if i > 0 && bounds[i-1] > lo {
				lo = bounds[i-1]
			}
			hi := *h.Max
			if i < len(bounds) && bounds[i] < hi {
				hi = bounds[i]
			}
			if hi < lo {
				hi = lo
			}
			frac := (rank - cum) / float64(c)
			v := lo + (hi-lo)*frac
			return &v
		}
		cum += float64(c)
	}
	return ptr(*h.Max)
}

// Mean returns the mean or nil.
func (h *Hist) Mean() *float64 {
	if h == nil || h.N == 0 {
		return nil
	}
	return ptr(h.Sum / float64(h.N))
}

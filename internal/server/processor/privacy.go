package processor

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Privacy applies the phone-number privacy setting before numbers are stored:
// full (as dialed), masked (keep prefix and last digits) or hash (keyed
// HMAC-SHA256, hex, 16 bytes). Search uses the same transformation on the
// query (see SearchForm), so search works in every mode.
type Privacy struct {
	Mode       string // full | masked | hash
	KeepPrefix int
	KeepSuffix int
	Key        []byte
}

// Number transforms one number.
func (p *Privacy) Number(n string) string {
	if n == "" || p == nil {
		return n
	}
	switch p.Mode {
	case "masked":
		r := []rune(n)
		if len(r) <= p.KeepPrefix+p.KeepSuffix {
			return strings.Repeat("*", len(r))
		}
		return string(r[:p.KeepPrefix]) + strings.Repeat("*", len(r)-p.KeepPrefix-p.KeepSuffix) + string(r[len(r)-p.KeepSuffix:])
	case "hash":
		m := hmac.New(sha256.New, p.Key)
		m.Write([]byte(n))
		return "h:" + hex.EncodeToString(m.Sum(nil)[:16])
	}
	return n
}

// SearchForm returns the stored form for a full number typed in a search
// box, and whether the search must be exact (hash) or may use LIKE.
func (p *Privacy) SearchForm(n string) (string, bool) {
	if p.Mode == "hash" {
		return p.Number(n), true
	}
	if p.Mode == "masked" {
		return p.Number(n), true
	}
	return n, false
}

var numberFields = []string{"caller_number", "destination_number", "callee_number"}

// ApplyLeg masks number fields of a leg update in place.
func (p *Privacy) ApplyLeg(l *LegUpdate) {
	if p == nil || p.Mode == "full" || p.Mode == "" {
		return
	}
	for _, k := range numberFields {
		if v, ok := l.Str[k]; ok {
			l.Str[k] = p.Number(v)
		}
	}
}

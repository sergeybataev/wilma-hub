package grades

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Kind describes the classification of a raw Finnish Wilma grade.
type Kind string

const (
	KindNumeric  Kind = "numeric"
	KindPoints   Kind = "points"
	KindPercent  Kind = "percent"
	KindPassFail Kind = "pass_fail"
	KindVerbal   Kind = "verbal"
)

// NormalizedScore is the deterministic numeric projection of a raw Finnish grade.
type NormalizedScore struct {
	Raw          string
	GradeNumeric *float64 // Finnish 4.0-10.0 scale; nil if non-numeric
	ScorePct     *float64 // 0.0-100.0 for point-ratio or percentage grades; nil otherwise
	Kind         Kind
}

var (
	reNumeric = regexp.MustCompile(`^(10|[4-9])\s*(\+|-|½|1/2|[.,]5|[.,]25|[.,]75)?$`)
	rePoints  = regexp.MustCompile(`^(\d+(?:[.,]\d+)?)\s*/\s*(\d+(?:[.,]\d+)?)$`)
	rePercent = regexp.MustCompile(`^(\d+(?:[.,]\d+)?)\s*%$`)
)

var passFailTokens = map[string]struct{}{
	"s":   {},
	"hyv": {},
	"hyl": {},
	"o":   {},
	"k":   {},
	"p":   {},
	"t":   {},
}

// Normalize deterministically converts a raw Finnish Wilma grade string into a NormalizedScore.
func Normalize(raw string) NormalizedScore {
	trimmed := strings.TrimSpace(raw)
	res := NormalizedScore{Raw: trimmed}
	if trimmed == "" {
		res.Kind = KindVerbal
		return res
	}

	// Normalize common typographic minus signs and whitespace.
	norm := strings.NewReplacer("−", "-", "–", "-", "—", "-").Replace(trimmed)

	// 1. Point ratio (e.g. "21,5/24", "18 / 20")
	if m := rePoints.FindStringSubmatch(norm); m != nil {
		num, err1 := parseFloat(m[1])
		den, err2 := parseFloat(m[2])
		if err1 == nil && err2 == nil && den > 0 && num >= 0 {
			pct := math.Round((num/den)*10000) / 100
			if pct > 100 {
				pct = 100
			}
			res.ScorePct = &pct
			res.Kind = KindPoints
			return res
		}
	}

	// 2. Percentage (e.g. "85%", "92,5 %")
	if m := rePercent.FindStringSubmatch(norm); m != nil {
		pct, err := parseFloat(m[1])
		if err == nil && pct >= 0 && pct <= 100 {
			pct = math.Round(pct*100) / 100
			res.ScorePct = &pct
			res.Kind = KindPercent
			return res
		}
	}

	// 3. Finnish 4-10 scale (e.g. "8+", "9½", "9-", "8.5", "8,5", "10-")
	if m := reNumeric.FindStringSubmatch(norm); m != nil {
		base, err := strconv.ParseFloat(m[1], 64)
		if err == nil {
			val := base
			switch m[2] {
			case "+":
				val += 0.25
			case "-":
				val -= 0.25
			case "½", "1/2", ".5", ",5":
				val += 0.5
			case ".25", ",25":
				val += 0.25
			case ".75", ",75":
				val += 0.75
			}
			if val >= 4.0 && val <= 10.0 {
				val = math.Round(val*100) / 100
				res.GradeNumeric = &val
				res.Kind = KindNumeric
				return res
			}
		}
	}

	// 4. Pass/fail codes (S, Hyv, Hyl, O, K)
	low := strings.ToLower(strings.TrimSuffix(norm, "."))
	if _, ok := passFailTokens[low]; ok {
		res.Kind = KindPassFail
		return res
	}

	res.Kind = KindVerbal
	return res
}

func parseFloat(s string) (float64, error) {
	return strconv.ParseFloat(strings.ReplaceAll(s, ",", "."), 64)
}

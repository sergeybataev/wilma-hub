package grades

import "testing"

func TestNormalize(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	tests := []struct {
		raw      string
		wantKind Kind
		wantNum  *float64
		wantPct  *float64
	}{
		{"4", KindNumeric, f(4.0), nil},
		{"8", KindNumeric, f(8.0), nil},
		{"10", KindNumeric, f(10.0), nil},
		{"8+", KindNumeric, f(8.25), nil},
		{"8-", KindNumeric, f(7.75), nil},
		{"9−", KindNumeric, f(8.75), nil},
		{"10-", KindNumeric, f(9.75), nil},
		{"8½", KindNumeric, f(8.5), nil},
		{"9 1/2", KindNumeric, f(9.5), nil},
		{"8,5", KindNumeric, f(8.5), nil},
		{"8.5", KindNumeric, f(8.5), nil},
		{"21,5/24", KindPoints, nil, f(89.58)},
		{"18/20", KindPoints, nil, f(90.0)},
		{"45 / 50", KindPoints, nil, f(90.0)},
		{"85%", KindPercent, nil, f(85.0)},
		{"92,5 %", KindPercent, nil, f(92.5)},
		{"S", KindPassFail, nil, nil},
		{"Hyv", KindPassFail, nil, nil},
		{"Hyl", KindPassFail, nil, nil},
		{"O", KindPassFail, nil, nil},
		{"", KindVerbal, nil, nil},
		{"Erinomainen työskentely", KindVerbal, nil, nil},
		{"10+", KindVerbal, nil, nil}, // out of 4-10 bounds
		{"4-", KindVerbal, nil, nil},  // out of 4-10 bounds
	}

	for _, tc := range tests {
		t.Run(tc.raw, func(t *testing.T) {
			got := Normalize(tc.raw)
			if got.Kind != tc.wantKind {
				t.Fatalf("Normalize(%q).Kind = %q, want %q", tc.raw, got.Kind, tc.wantKind)
			}
			if (got.GradeNumeric == nil) != (tc.wantNum == nil) {
				t.Fatalf("Normalize(%q).GradeNumeric = %v, want %v", tc.raw, got.GradeNumeric, tc.wantNum)
			}
			if got.GradeNumeric != nil && *got.GradeNumeric != *tc.wantNum {
				t.Fatalf("Normalize(%q).GradeNumeric = %v, want %v", tc.raw, *got.GradeNumeric, *tc.wantNum)
			}
			if (got.ScorePct == nil) != (tc.wantPct == nil) {
				t.Fatalf("Normalize(%q).ScorePct = %v, want %v", tc.raw, got.ScorePct, tc.wantPct)
			}
			if got.ScorePct != nil && *got.ScorePct != *tc.wantPct {
				t.Fatalf("Normalize(%q).ScorePct = %v, want %v", tc.raw, *got.ScorePct, *tc.wantPct)
			}
		})
	}
}

package resolvers

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNextCopyName(t *testing.T) {
	tests := []struct {
		name     string
		source   string
		existing []string
		want     string
	}{
		{"first copy", "Evening p36", []string{"Evening p36"}, "Evening p36 (2)"},
		{
			"copy of a copy",
			"Evening p36 (2)",
			[]string{"Evening p36", "Evening p36 (2)", "Evening p36 (3)", "Evening p36 (4)", "Evening p36 (5)"},
			"Evening p36 (6)",
		},
		{"old Copy suffixes", "Evening Copy Copy", []string{"Evening", "Evening Copy", "Evening Copy Copy"}, "Evening (2)"},
		{"trailing number without parentheses", "Act 2", []string{"Act 2", "Act 3"}, "Act 2 (2)"},
		{"four digit year", "Tour (2019)", []string{"Tour (2019)"}, "Tour (2019) (2)"},

		{"year is not a copy number", "Tour", []string{"Tour", "Tour (2019)"}, "Tour (2)"},
		{"base comparison is case sensitive", "Evening", []string{"Evening", "evening (5)"}, "Evening (2)"},
		{"regex characters in base", "A+B (x)", []string{"A+B (x)", "A+B (x) (2)", "AAB x (9)"}, "A+B (x) (3)"},
		{"Copy alone is not a suffix", "Copy", []string{"Copy"}, "Copy (2)"},
		{"empty base uses source", " (2)", []string{" (2)"}, "(2) (2)"},
		{"gap is not filled", "X", []string{"X", "X (2)", "X (7)"}, "X (8)"},

		{"suffixes are case insensitive", "Evening COPY (Copy) (3)", nil, "Evening (2)"},
		{"only exact matches count", "X", []string{"X  (4)", "X (5) ", "X(6)", "X (7) b", "XY (8)", "X ()", "X (+9)"}, "X (2)"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, nextCopyName(tt.source, tt.existing))
		})
	}
}

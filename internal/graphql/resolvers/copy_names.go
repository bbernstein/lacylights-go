package resolvers

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The frontend names duplicated cues by these same rules; change both together.
var (
	// copySuffix matches any run of trailing copy markers: " (n)", " (copy)" or " copy".
	copySuffix = regexp.MustCompile(`(?i)(\s+(\(\d{1,3}\)|\(copy\)|copy))+$`)
	// copyNumber matches what follows the base name in a numbered copy.
	copyNumber = regexp.MustCompile(`^ \((\d{1,3})\)$`)
)

// nextCopyName returns the name for a duplicate of source: "<base> (n)", where
// n is one more than the highest number among existing names "<base> (n)".
// The first copy is "(2)" and gaps are not filled.
func nextCopyName(source string, existing []string) string {
	base := copySuffix.ReplaceAllString(source, "")
	if base == "" {
		base = strings.TrimSpace(source)
	}

	highest := 1
	for _, name := range existing {
		rest, ok := strings.CutPrefix(name, base)
		if !ok {
			continue
		}
		if m := copyNumber.FindStringSubmatch(rest); m != nil {
			n, _ := strconv.Atoi(m[1]) // 1 to 3 digits always parses
			highest = max(highest, n)
		}
	}
	return fmt.Sprintf("%s (%d)", base, highest+1)
}

package gitstore

import "strings"

// DiffLine represents a single line in a line-by-line file comparison.
type DiffLine struct {
	Type    string `json:"type"` // "context", "add", "del"
	OldLine int    `json:"old_line,omitempty"`
	NewLine int    `json:"new_line,omitempty"`
	Text    string `json:"text"`
}

// FileDiffResult holds the structured line diff and summary counts between two versions of a file.
type FileDiffResult struct {
	Path      string     `json:"path"`
	FromRef   string     `json:"from_ref"`
	ToRef     string     `json:"to_ref"`
	Additions int        `json:"additions"`
	Deletions int        `json:"deletions"`
	Lines     []DiffLine `json:"lines"`
}

func splitDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// BuildLineDiff computes a line-level LCS diff between oldText and newText.
func BuildLineDiff(oldText, newText string) ([]DiffLine, int, int) {
	a := splitDiffLines(oldText)
	b := splitDiffLines(newText)
	n, m := len(a), len(b)

	// Guard against huge files: fall back to whole-file delete/add if DP table would exceed ~4M cells.
	if n*m > 4_000_000 {
		out := make([]DiffLine, 0, n+m)
		for i, line := range a {
			out = append(out, DiffLine{Type: "del", OldLine: i + 1, Text: line})
		}
		for j, line := range b {
			out = append(out, DiffLine{Type: "add", NewLine: j + 1, Text: line})
		}
		return out, m, n
	}

	// Standard bottom-up LCS length table
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	var out []DiffLine
	adds, dels := 0, 0
	i, j := 0, 0
	for i < n && j < m {
		if a[i] == b[j] {
			out = append(out, DiffLine{Type: "context", OldLine: i + 1, NewLine: j + 1, Text: a[i]})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			out = append(out, DiffLine{Type: "del", OldLine: i + 1, Text: a[i]})
			dels++
			i++
		} else {
			out = append(out, DiffLine{Type: "add", NewLine: j + 1, Text: b[j]})
			adds++
			j++
		}
	}
	for i < n {
		out = append(out, DiffLine{Type: "del", OldLine: i + 1, Text: a[i]})
		dels++
		i++
	}
	for j < m {
		out = append(out, DiffLine{Type: "add", NewLine: j + 1, Text: b[j]})
		adds++
		j++
	}
	return out, adds, dels
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

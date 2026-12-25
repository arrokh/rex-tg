package miniapp

import (
	"regexp"
	"strconv"
	"strings"
)

// Agents sometimes write a list without the line breaks that Markdown needs:
// "Steps: 1. build 2. test", or "2. test" right under a paragraph. Such points
// render as one paragraph, and the Annotate page can then only mark them
// together. separateListPoints gives each point its own line.

var (
	// listPoint is a line that starts a point: 1. 1) (1) - * + •
	listPoint = regexp.MustCompile(`^([ \t]*)(?:(\d{1,3})[.)]|\((\d{1,3})\)|([-*+])|[•◦▪‣])[ \t]+\S`)
	// numberMark is a number of a run inside a line.
	numberMark = regexp.MustCompile(`(?:^|[ \t])(\(?)(\d{1,3})([.)])[ \t]+`)
	bulletMark = regexp.MustCompile(`[ \t]*[•◦▪‣][ \t]+`)
	dashMark   = regexp.MustCompile(`[ \t]+-[ \t]+`)
	fenceLine  = regexp.MustCompile("^[ \\t]*(?:>[ \\t]*)*(?:(?:[-*+]|\\d{1,3}[.)])[ \\t]+)*(`{3,}|~{3,})")
)

// separateListPoints puts every point of a list on its own line, so that it
// renders as its own block. Code blocks, tables, and quotes stay as they are.
func separateListPoints(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	fence := ""
	inList := false
	for i, line := range lines {
		if m := fenceLine.FindStringSubmatch(line); m != nil {
			switch {
			case fence == "":
				fence = m[1]
			case m[1][0] == fence[0] && len(m[1]) >= len(fence) && strings.Trim(line, " \t>"+fence[:1]) == "":
				fence = ""
			}
			out = append(out, line)
			continue
		}
		if fence != "" {
			out = append(out, line)
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			out = append(out, line)
			continue
		}
		indented := line[0] == ' ' || line[0] == '\t'
		if !indented && (len(out) == 0 || strings.TrimSpace(out[len(out)-1]) == "") {
			inList = false // a new block; the point below sets it again
		}
		if strings.Contains(line, "|") || trimmed[0] == '>' || trimmed[0] == '#' || indentedCode(line, inList, len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "") {
			out = append(out, line)
			continue
		}
		next := ""
		if i+1 < len(lines) {
			next = lines[i+1]
		}
		for _, part := range splitPoints(line, next) {
			m := listPoint.FindStringSubmatch(part)
			if m == nil {
				out = append(out, part)
				continue
			}
			// Markdown starts a list inside a paragraph only for a bullet or
			// for number 1, and it does not know "(1)" and "•".
			markdown := m[2] != "" || m[4] != ""
			starts := m[4] != "" || m[2] == "1"
			if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" && (!markdown || (!inList && !starts)) {
				out = append(out, "")
			}
			inList = markdown
			out = append(out, part)
		}
	}
	return strings.Join(out, "\n")
}

// indentedCode tells a line that Markdown can show as code because of its
// indentation. In a list, that needs a blank line and more spaces.
func indentedCode(line string, inList, afterBlank bool) bool {
	n := 0
	for _, r := range line {
		if r == '\t' {
			n += 4
		} else if r == ' ' {
			n++
		} else {
			break
		}
	}
	if inList {
		return afterBlank && n >= 6
	}
	return n >= 4
}

// splitPoints splits a line that holds several points. A run starts at the
// start of the line or after a colon, so "see step 2. Then" stays whole.
func splitPoints(line, next string) []string {
	code := codeSpans(line)
	starts := func(at int) bool {
		before := strings.TrimRight(line[:at], " \t")
		return before == "" || strings.HasSuffix(before, ":") || strings.HasSuffix(before, ":**")
	}

	var cuts []int
	want := 0
	for _, m := range numberMark.FindAllStringSubmatchIndex(line, -1) {
		at := m[2] // the "(" or the number
		n, _ := strconv.Atoi(line[m[4]:m[5]])
		if code[at] || m[1] == len(line) || (m[2] != m[3] && line[m[6]] != ')') {
			continue
		}
		if len(cuts) == 0 {
			if n == 1 && starts(at) { // "Note: 3. The" is no list
				cuts, want = append(cuts, at), n+1
			}
		} else if n == want {
			cuts, want = append(cuts, at), n+1
		}
	}
	if len(cuts) >= 2 {
		// The next line goes on with a number of this run: the run's own
		// numbers are on their own lines, and this one is only mentioned.
		if m := listPoint.FindStringSubmatch(next); m != nil {
			if n, err := strconv.Atoi(m[2] + m[3]); err == nil && n < want {
				return []string{line}
			}
		}
		return cutLine(line, cuts)
	}

	for _, mark := range []*regexp.Regexp{bulletMark, dashMark} {
		cuts = cuts[:0]
		for _, m := range mark.FindAllStringIndex(line, -1) {
			at := m[0] + len(line[m[0]:m[1]]) - len(strings.TrimLeft(line[m[0]:m[1]], " \t"))
			if code[at] || m[1] == len(line) || (len(cuts) == 0 && mark == dashMark && (strings.TrimSpace(line[:at]) == "" || !starts(at))) {
				continue
			}
			cuts = append(cuts, at)
		}
		if len(cuts) >= 2 {
			return cutLine(line, cuts)
		}
	}
	return []string{line}
}

// cutLine cuts a line before each point, and keeps the line's indentation.
func cutLine(line string, cuts []int) []string {
	indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
	var out []string
	if head := strings.TrimRight(line[:cuts[0]], " \t"); strings.TrimSpace(head) != "" {
		out = append(out, head)
	}
	for i, at := range cuts {
		end := len(line)
		if i+1 < len(cuts) {
			end = cuts[i+1]
		}
		out = append(out, indent+strings.TrimRight(line[at:end], " \t"))
	}
	return out
}

// codeSpans marks the bytes of a line that are inside backticks.
func codeSpans(line string) []bool {
	in := make([]bool, len(line)+1)
	for i := 0; i < len(line); {
		if line[i] != '`' {
			i++
			continue
		}
		n := 1
		for i+n < len(line) && line[i+n] == '`' {
			n++
		}
		end := -1
		for j := i + n; j < len(line); {
			if line[j] != '`' {
				j++
				continue
			}
			k := 1
			for j+k < len(line) && line[j+k] == '`' {
				k++
			}
			if k == n {
				end = j + k
				break
			}
			j += k
		}
		if end < 0 {
			i += n
			continue
		}
		for ; i < end; i++ {
			in[i] = true
		}
	}
	return in
}

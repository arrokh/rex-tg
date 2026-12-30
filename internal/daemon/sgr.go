package daemon

import (
	"strconv"
	"strings"
)

// sgrStyle is what rex-tg reads from a terminal's style sequences (ESC [ … m).
type sgrStyle struct {
	bold, dim bool
	color     bool // the text has a color; white, grey, and black do not count
}

// read applies the parameters of one sequence.
func (s *sgrStyle) read(params string) {
	if strings.ContainsAny(params, "?<=>") {
		return // not a style
	}
	ps := strings.Split(params, ";")
	for i := 0; i < len(ps); i++ {
		p := ps[i]
		if kind, values, ok := strings.Cut(p, ":"); ok { // 38:5:n, 38:2::r:g:b
			if kind == "38" {
				s.color = isColor(strings.Split(values, ":"))
			}
			continue
		}
		switch p {
		case "", "0":
			*s = sgrStyle{}
		case "1":
			s.bold = true
		case "2":
			s.dim = true
		case "22":
			s.bold, s.dim = false, false
		case "38", "48", "58": // a color: its values follow
			n := 0
			if i+1 < len(ps) && ps[i+1] == "5" {
				n = 2
			} else if i+1 < len(ps) && ps[i+1] == "2" {
				n = 4
			}
			if p == "38" {
				s.color = isColor(ps[i+1 : min(i+1+n, len(ps))])
			}
			i += n
		case "31", "32", "33", "34", "35", "36", "91", "92", "93", "94", "95", "96":
			s.color = true
		case "30", "37", "39", "90", "97":
			s.color = false
		}
	}
}

// isColor tells whether the values of a color (5;n or 2;r;g;b) are more than a
// shade of grey.
func isColor(v []string) bool {
	num := func(s string) int {
		n, _ := strconv.Atoi(s)
		return n
	}
	var r, g, b int
	switch {
	case len(v) == 2 && v[0] == "5":
		n := num(v[1])
		if n < 16 {
			return n%8 != 0 && n%8 != 7
		}
		if n >= 232 {
			return false
		}
		n -= 16
		r, g, b = n/36*51, n/6%6*51, n%6*51
	case len(v) >= 4 && v[0] == "2":
		v = v[len(v)-3:]
		r, g, b = num(v[0]), num(v[1]), num(v[2])
	default:
		return false
	}
	return max(r, g, b)-min(r, g, b) >= 40
}

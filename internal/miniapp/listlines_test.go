package miniapp

import (
	"strings"
	"testing"
)

func TestSeparateListPoints(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"numbers in one line", "1. satu 2. dua 3. tiga", "1. satu\n2. dua\n3. tiga"},
		{"numbers after a colon", "Langkah: 1) build 2) test", "Langkah:\n1) build\n2) test"},
		{"parentheses", "Opsi: (1) cepat (2) aman", "Opsi:\n\n(1) cepat\n\n(2) aman"},
		{"number under a paragraph", "lanjut:\n2. dua\n3. tiga", "lanjut:\n\n2. dua\n3. tiga"},
		{"dots in one line", "Isi: • a • b", "Isi:\n\n• a\n\n• b"},
		{"dots on lines", "Isi:\n• a\n• b", "Isi:\n\n• a\n\n• b"},
		{"dashes after a colon", "Isi: - a - b", "Isi:\n- a\n- b"},
		{"nested keeps its indentation", "- x\n  1. a 2. b", "- x\n  1. a\n  2. b"},

		{"a good list", "Intro\n\n1. a\n2. b\n\n- c\n- d", ""},
		{"a wrapped point", "1. a\n   more\n2. b", ""},
		{"a mentioned step", "Go to step 2. Then stop at 3. Done", ""},
		{"a mentioned next step", "1. Skip to 2. now\n2. b", ""},
		{"a dash in a point", "- name - text - more", ""},
		{"prose with dashes", "one - two - three", ""},
		{"versions", "1. Go 1.27 and 2.5 are fine", ""},
		{"a code span", "1. run `a 2. b`", ""},
		{"a code block", "```\n1. a 2. b\n```", ""},
		{"an indented code block", "x\n\n    1. a 2. b", ""},
		{"a run that does not start at 1", "Note: 3. The value was 4. Then", ""},
		{"code that starts in a point", "- ```\n  Steps: 1. a 2. b\n  ```\n- x", ""},
		{"indented code in a point", "- x\n\n      1. a 2. b", ""},
		{"a table", "| 1. a 2. b |\n|---|", ""},
	} {
		want := tc.want
		if want == "" {
			want = tc.in
		}
		if got := separateListPoints(tc.in); got != want {
			t.Errorf("%s: %q, want %q", tc.name, got, want)
		}
	}
	for in, want := range map[string]int{
		"Langkah: 1. a 2. b 3. c": 3,
		"teks\n2. b\n3. c":        2,
	} {
		if got := strings.Count(RenderAnswer(separateListPoints(in)), "<li>"); got != want {
			t.Errorf("%q renders %d points, want %d", in, got, want)
		}
	}
}

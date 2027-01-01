package miniapp

import "testing"

func TestOwnMermaid(t *testing.T) {
	const own = `src="/mermaid-12.0.0.min.js"`
	for in, want := range map[string]string{
		`<script src="../../x/mermaid/mermaid.min.js"></script>`:                             `<script ` + own + `></script>`,
		`<script defer src='https://cdn.jsdelivr.net/npm/mermaid@11/dist/mermaid.min.js?x'>`: `<script defer ` + own + `>`,
		`<script src="https://cdn.jsdelivr.net/npm/mermaid"></script>`:                       `<script ` + own + `></script>`,
		`<script src="mermaid-11.4.0.js"></script>`:                                          `<script ` + own + `></script>`,
		`<script src="app.js"></script><p>mermaid.min.js</p>`:                                `<script src="app.js"></script><p>mermaid.min.js</p>`,
		`<script src="/mermaid/app.js"></script>`:                                            `<script src="/mermaid/app.js"></script>`,
		"<script type=\"module\">\nimport mermaid from 'https://cdn.jsdelivr.net/npm/mermaid@11/dist/mermaid.esm.min.mjs';\nmermaid.initialize({})</script>": "<script " + own + "></script><script type=\"module\">\nconst mermaid = window.mermaid;\nmermaid.initialize({})</script>",
		`<script type="module">import x from "./app.js"</script>`: `<script type="module">import x from "./app.js"</script>`,
	} {
		if got := ownMermaid(in); got != want {
			t.Errorf("%s\ngot  %s\nwant %s", in, got, want)
		}
	}
}

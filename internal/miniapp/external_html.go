package miniapp

import (
	"html"
	"net/http"
	"path"
	"regexp"
	"strings"
)

// An HTML file opened in a browser runs its own scripts: agents write pages that
// draw with them, such as Mermaid diagrams. The file is not trusted, so it gets
// nothing but itself. It is in a frame of a page without scripts:
//
//   - sandbox="allow-scripts" gives it an origin of its own: no cookies, no
//     storage, no rex-tg, no popups, no forms, and no way to move the page.
//   - The policy, which the frame inherits, has no network: no requests, and only
//     pictures and fonts that are in the file. frame-src 'none' keeps a script
//     from moving its own frame to an address that carries the text away. A top
//     page could do that, and no policy can stop it there.
//
// The only file that it can load is rex-tg's own Mermaid.

const mermaidFile = "/mermaid-12.0.0.min.js"

var (
	scriptSrcRe = regexp.MustCompile(`(?i)(<script\b[^>]*?\bsrc\s*=\s*)("[^"]*"|'[^']*')`)
	mermaidRe   = regexp.MustCompile(`(?i)^mermaid(?:[-.@][\w.-]*)?\.m?js$|^mermaid(?:@[\w.-]+)?$`)
	// import mermaid from "https://…/mermaid.esm.min.mjs";
	mermaidImportRe = regexp.MustCompile(`(?i)import\s+(?:\*\s+as\s+)?(\w+)\s+from\s*["'][^"']*/(?:mermaid(?:@[\w.-]+)?|mermaid[\w.-]*\.m?js)["'];?`)
	moduleScriptRe  = regexp.MustCompile(`(?i)<script\b[^>]*\btype\s*=\s*["']?module\b`)
)

// ownMermaid gives a page rex-tg's Mermaid in the place of a file next to it or
// on another site, which it cannot load.
func ownMermaid(source string) string {
	source = scriptSrcRe.ReplaceAllStringFunc(source, func(tag string) string {
		m := scriptSrcRe.FindStringSubmatch(tag)
		address, _, _ := strings.Cut(html.UnescapeString(m[2][1:len(m[2])-1]), "?")
		address, _, _ = strings.Cut(address, "#")
		if !mermaidRe.MatchString(path.Base(address)) {
			return tag
		}
		return m[1] + `"` + mermaidFile + `"`
	})
	if mermaidImportRe.MatchString(source) {
		source = mermaidImportRe.ReplaceAllString(source, "const $1 = window.mermaid;")
		if at := moduleScriptRe.FindStringIndex(source); at != nil {
			source = source[:at[0]] + `<script src="` + mermaidFile + `"></script>` + source[at[0]:]
		}
	}
	return source
}

func writeExternalHTML(w http.ResponseWriter, r *http.Request, name, source string) {
	h := w.Header()
	policy := h.Get("Content-Security-Policy")
	// Both schemes: tailscale serve ends TLS, and Safari takes no address without one.
	own := " https://" + r.Host + mermaidFile + " http://" + r.Host + mermaidFile
	policy = strings.Replace(policy, "script-src 'none'", "script-src 'unsafe-inline'"+own, 1)
	if r.URL.Query().Get("frame") == "1" { // the preview in the Mini App
		h.Set("X-Frame-Options", "SAMEORIGIN")
		policy = strings.Replace(policy, "frame-ancestors 'none'", "frame-ancestors 'self'", 1)
	}
	h.Set("Content-Security-Policy", strings.TrimSuffix(policy, "sandbox")+"sandbox allow-scripts")
	page := `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover"><title>` + html.EscapeString(name) +
		`</title><style>html,body{margin:0;height:100%;overflow:hidden}iframe{display:block;width:100%;height:100%;border:0}</style></head><body>` +
		`<iframe sandbox="allow-scripts" title="` + html.EscapeString(name) + `" srcdoc="` + html.EscapeString(ownMermaid(source)) + `"></iframe></body></html>`
	_, _ = w.Write([]byte(page))
}

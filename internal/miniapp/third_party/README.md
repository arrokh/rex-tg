# Vendored files

`xterm-5.5.0.js` and `xterm-5.5.0.css` are `lib/xterm.js` and `css/xterm.css` of the npm package `@xterm/xterm` 5.5.0 (MIT, see `LICENSE-xterm`), unchanged. The live screen draws the pane with it.

The package tarball was checked against the registry's integrity value:

```
https://registry.npmjs.org/@xterm/xterm/-/xterm-5.5.0.tgz
sha512-hqJHYaQb5OptNunnyAnkHyM8aCjZ1MEIDTQu1iIbbTD/xops91NB5yq1ZK/dC2JDbVWtF23zUtl9JE2NqwT87A==
```

To update: download the new tarball, check its `dist.integrity`, copy the two files under new names, and change the names in `app.js` and `miniapp.go`.

`mermaid-12.0.0.min.js.gz` is the minified `dist/mermaid.min.js` from Mermaid 12.0.0 (MIT), compressed with gzip without changing the JavaScript. The package tarball's pnpm lock integrity is `sha512-/wQXC9iBxoGV8p3erbvaXs9h77VyLDBH6GdayVjj3hEcSQhFU4N1WUhUppotCEqlIxI2pRMwjwBSwTB1MfZBgQ==`; the uncompressed minified file's SHA-256 is `28fca7ae6ebc7ed7bb63bde63136a74bfef14f296a57e403657eeb8b32836073`. The browser loads it only when a Markdown page has a Mermaid fence. The Mini App removes Mermaid config directives and front matter, strips HTML-like markup from diagram labels, and uses `strict` security with HTML labels disabled. It removes links, `foreignObject` elements, scripts, and event attributes from the resulting SVG; it never invokes diagram action bindings. Invalid diagrams remain as code.

`ui-sdk-0.1.0-beta.24.js.gz` and `ui-sdk-0.1.0-beta.24.css` are locally served UI SDK assets for Mini App controls, drawers, command navigation, status timelines, resizable layouts, dialogs, and trees. The JavaScript is built from the pinned Apache-2.0 packages in `ui-sdk/`; package integrity values, license, bundle hashes, and reproducible build steps are in `ui-sdk/README.md`. The uncompressed JavaScript bundle is 509,453 bytes; gzip is 177,766 bytes.

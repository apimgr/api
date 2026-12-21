package graphql

import (
	"fmt"
	"strings"

	"github.com/apimgr/api/src/common/theme"
)

// UIStylesheets returns the locally served, pinned stylesheets for the
// shared GraphiQL documentation page.
func UIStylesheets() []string {
	return []string{
		"/static/vendor/graphiql/graphiql.min.css",
		theme.GeneratedStylesheetURL("graphql-theme.css", ThemeCSS()),
	}
}

// ThemeCSS renders GraphiQL overrides from the canonical theme palettes.
func ThemeCSS() string {
	var b strings.Builder
	b.WriteString(theme.PaletteCSS(".graphiql-container", theme.ThemePaletteDark, theme.ThemePaletteLight))
	b.WriteString(graphiqlRules(theme.ThemePaletteDark, false))
	b.WriteString(graphiqlRules(theme.ThemePaletteLight, true))
	b.WriteString("@media (prefers-color-scheme: dark) {\n")
	b.WriteString(graphiqlRules(theme.ThemePaletteDark, false, ".graphiql-container:not(.theme-dark):not(.theme-light)", "html.theme-auto .graphiql-container"))
	b.WriteString("}\n@media (prefers-color-scheme: light) {\n")
	b.WriteString(graphiqlRules(theme.ThemePaletteLight, true, ".graphiql-container:not(.theme-dark):not(.theme-light)", "html.theme-auto .graphiql-container"))
	b.WriteString("}\n")
	return b.String()
}

func graphiqlRules(p theme.ThemePalette, light bool, roots ...string) string {
	if len(roots) == 0 {
		mode := "dark"
		if light {
			mode = "light"
		}
		roots = []string{".graphiql-container.theme-" + mode, "html.theme-" + mode + " .graphiql-container"}
	}
	var b strings.Builder
	for _, root := range roots {
		fmt.Fprintf(&b, "%s { background: %s; color: %s; }\n", root, p.Background, p.Foreground)
		fmt.Fprintf(&b, "%s .CodeMirror { background: %s; color: %s; }\n", root, p.Background, p.Foreground)
		fmt.Fprintf(&b, "%s .CodeMirror-gutters { background: %s; border-inline-end: 1px solid %s; }\n", root, p.SurfaceAlt, p.Border)
		fmt.Fprintf(&b, "%s .result-window { background: %s; color: %s; }\n", root, p.Background, p.Foreground)
		fmt.Fprintf(&b, "%s .execute-button { background: %s; color: %s; }\n", root, p.Success, p.Background)
		fmt.Fprintf(&b, "%s .toolbar-button { background: %s; color: %s; border: 1px solid %s; }\n", root, p.SurfaceAlt, p.Foreground, p.Border)
		fmt.Fprintf(&b, "%s input, %s textarea { background: %s; color: %s; border: 1px solid %s; }\n", root, root, p.Surface, p.Foreground, p.Border)
	}
	return b.String()
}

// UIScripts returns the locally served, pinned scripts in dependency order.
func UIScripts() []string {
	return []string{
		"/static/vendor/graphiql/react.production.min.js",
		"/static/vendor/graphiql/react-dom.production.min.js",
		"/static/vendor/graphiql/graphiql.min.js",
		"/static/js/docs-graphql.js",
	}
}

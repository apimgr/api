package swagger

import (
	"fmt"
	"strings"

	"github.com/apimgr/api/src/common/theme"
)

// UIStylesheets returns the locally served, pinned stylesheets for the
// shared Swagger documentation page.
func UIStylesheets() []string {
	return []string{
		"/static/vendor/swagger-ui/swagger-ui.css",
		theme.GeneratedStylesheetURL("swagger-theme.css", ThemeCSS()),
	}
}

// ThemeCSS renders the documentation overrides from the canonical palettes.
func ThemeCSS() string {
	var b strings.Builder
	b.WriteString(theme.PaletteCSS(".swagger-ui", theme.ThemePaletteDark, theme.ThemePaletteLight))
	b.WriteString(swaggerRules(theme.ThemePaletteDark, false))
	b.WriteString(swaggerRules(theme.ThemePaletteLight, true))
	b.WriteString("@media (prefers-color-scheme: dark) {\n")
	b.WriteString(swaggerRules(theme.ThemePaletteDark, false, ".swagger-ui:not(.theme-dark):not(.theme-light)", "html.theme-auto .swagger-ui"))
	b.WriteString("}\n@media (prefers-color-scheme: light) {\n")
	b.WriteString(swaggerRules(theme.ThemePaletteLight, true, ".swagger-ui:not(.theme-dark):not(.theme-light)", "html.theme-auto .swagger-ui"))
	b.WriteString("}\n")
	return b.String()
}

func swaggerRules(p theme.ThemePalette, light bool, roots ...string) string {
	if len(roots) == 0 {
		mode := "dark"
		if light {
			mode = "light"
		}
		roots = []string{".swagger-ui.theme-" + mode, "html.theme-" + mode + " .swagger-ui"}
	}
	var b strings.Builder
	for _, root := range roots {
		fmt.Fprintf(&b, "%s { background: %s; color: %s; }\n", root, p.Background, p.Foreground)
		fmt.Fprintf(&b, "%s .topbar { background: %s; border-bottom: 1px solid %s; }\n", root, p.SurfaceAlt, p.Border)
		fmt.Fprintf(&b, "%s .info .title, %s .opblock-tag { color: %s; }\n", root, root, p.Foreground)
		for _, method := range []struct {
			name  string
			color string
		}{{"get", p.Info}, {"post", p.Success}, {"put", p.Warning}, {"delete", p.Error}, {"patch", p.Primary}} {
			fmt.Fprintf(&b, "%s .opblock.opblock-%s { background: color-mix(in srgb, %s 10%%, transparent); border-color: %s; }\n", root, method.name, method.color, method.color)
		}
		fmt.Fprintf(&b, "%s input, %s textarea, %s select { background: %s; color: %s; border: 1px solid %s; }\n", root, root, root, p.Surface, p.Foreground, p.Border)
		buttonColor, buttonText := p.Border, p.Foreground
		if light {
			buttonColor, buttonText = p.Primary, p.Background
		}
		fmt.Fprintf(&b, "%s .btn { background: %s; color: %s; border-color: %s; }\n", root, buttonColor, buttonText, p.Border)
	}
	return b.String()
}

// UIScripts returns the locally served, pinned scripts in dependency order.
func UIScripts() []string {
	return []string{
		"/static/vendor/swagger-ui/swagger-ui-bundle.js",
		"/static/vendor/swagger-ui/swagger-ui-standalone-preset.js",
		"/static/js/docs-swagger.js",
	}
}

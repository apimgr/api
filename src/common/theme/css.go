package theme

import (
	"crypto/sha256"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// GeneratedStylesheetStamp hashes the path and exact generated content.
func GeneratedStylesheetStamp(path, content string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(path+"\x00"+content)))
}

// GeneratedStylesheetURL returns the cache-keyed URL for generated CSS.
func GeneratedStylesheetURL(name, content string) string {
	path := "/static/css/" + name
	return path + "?v=" + GeneratedStylesheetStamp(path, content)
}

// RuntimeCSS emits configuration-dependent tokens for the shared UI.
func RuntimeCSS(duration, warningDuration int, accent string) string {
	var b strings.Builder
	b.WriteString("@layer tokens {\n:root, html.theme-dark, html.theme-auto {\n")
	fmt.Fprintf(&b, "  --toast-duration: %ds;\n  --toast-duration-warning: %ds;\n", duration, warningDuration)
	if primary, ok := normalizeAccent(accent); ok {
		dark := deriveAccent(primary, ThemePaletteDark.Background)
		light := deriveAccent(primary, ThemePaletteLight.Background)
		fmt.Fprintf(&b, "  --color-primary: %s;\n  --color-primary-bg: %s;\n}\nhtml.theme-light {\n  --color-primary: %s;\n  --color-primary-bg: %s;\n}\n", dark, rgba(dark, "0.15"), light, rgba(light, "0.12"))
		fmt.Fprintf(&b, "@media (prefers-color-scheme: light) {\nhtml.theme-auto {\n  --color-primary: %s;\n  --color-primary-bg: %s;\n}\n}\n", light, rgba(light, "0.12"))
	} else {
		b.WriteString("}\n")
	}
	b.WriteString("}\n")
	return b.String()
}

func normalizeAccent(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if len(value) != 7 || value[0] != '#' {
		return "", false
	}
	if _, err := strconv.ParseUint(value[1:], 16, 24); err != nil {
		return "", false
	}
	return strings.ToLower(value), true
}

func deriveAccent(value, background string) string {
	r, g, b := parseHex(value)
	h, s, l := rgbToHSL(r, g, b)
	br, bg, bb := parseHex(background)
	if contrast(r, g, b, br, bg, bb) >= 4.5 {
		return value
	}
	step := 1.0
	if luminance(br, bg, bb) >= 0.5 {
		step = -1
	}
	for candidate := l + step/100; candidate >= 0 && candidate <= 1; candidate += step / 100 {
		cr, cg, cb := hslToRGB(h, s, candidate)
		if contrast(cr, cg, cb, br, bg, bb) >= 4.5 {
			return fmt.Sprintf("#%02x%02x%02x", cr, cg, cb)
		}
	}
	return value
}

func parseHex(value string) (int, int, int) {
	n, _ := strconv.ParseUint(strings.TrimPrefix(value, "#"), 16, 24)
	return int(n >> 16), int((n >> 8) & 255), int(n & 255)
}

func rgbToHSL(r, g, b int) (float64, float64, float64) {
	rf, gf, bf := float64(r)/255, float64(g)/255, float64(b)/255
	max, min := math.Max(rf, math.Max(gf, bf)), math.Min(rf, math.Min(gf, bf))
	l := (max + min) / 2
	if max == min {
		return 0, 0, l
	}
	d := max - min
	s := d / (1 - math.Abs(2*l-1))
	var h float64
	switch max {
	case rf:
		h = math.Mod((gf-bf)/d, 6)
	case gf:
		h = (bf-rf)/d + 2
	default:
		h = (rf-gf)/d + 4
	}
	h *= 60
	if h < 0 {
		h += 360
	}
	return h, s, l
}

func hslToRGB(h, s, l float64) (int, int, int) {
	c := (1 - math.Abs(2*l-1)) * s
	x := c * (1 - math.Abs(math.Mod(h/60, 2)-1))
	m := l - c/2
	var r, g, b float64
	switch {
	case h < 60:
		r, g = c, x
	case h < 120:
		r, g = x, c
	case h < 180:
		g, b = c, x
	case h < 240:
		g, b = x, c
	case h < 300:
		r, b = x, c
	default:
		r, b = c, x
	}
	return int(math.Round((r+m)*255)), int(math.Round((g+m)*255)), int(math.Round((b+m)*255))
}

func luminance(r, g, b int) float64 {
	linear := func(value int) float64 {
		c := float64(value) / 255
		if c <= 0.04045 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*linear(r) + 0.7152*linear(g) + 0.0722*linear(b)
}

func contrast(r, g, b, br, bg, bb int) float64 {
	a, z := luminance(r, g, b), luminance(br, bg, bb)
	if a < z {
		a, z = z, a
	}
	return (a + 0.05) / (z + 0.05)
}

func rgba(value, alpha string) string {
	r, g, b := parseHex(value)
	return fmt.Sprintf("rgb(%d %d %d / %s)", r, g, b, alpha)
}

// cssVarOrder lists the ThemePalette fields in the order they should be
// emitted as CSS custom properties, paired with their `--` variable name
// suffix (e.g. Background -> --theme-background).
var cssVarOrder = []struct {
	name  string
	value func(ThemePalette) string
}{
	{"background", func(p ThemePalette) string { return p.Background }},
	{"foreground", func(p ThemePalette) string { return p.Foreground }},
	{"primary", func(p ThemePalette) string { return p.Primary }},
	{"secondary", func(p ThemePalette) string { return p.Secondary }},
	{"accent", func(p ThemePalette) string { return p.Accent }},
	{"success", func(p ThemePalette) string { return p.Success }},
	{"warning", func(p ThemePalette) string { return p.Warning }},
	{"error", func(p ThemePalette) string { return p.Error }},
	{"info", func(p ThemePalette) string { return p.Info }},
	{"surface", func(p ThemePalette) string { return p.Surface }},
	{"surface-alt", func(p ThemePalette) string { return p.SurfaceAlt }},
	{"border", func(p ThemePalette) string { return p.Border }},
	{"muted", func(p ThemePalette) string { return p.Muted }},
}

// CSSVariables renders a ThemePalette as a map of CSS custom property names
// (without the leading "--") to hex values, for callers that need to emit
// or inspect individual properties (e.g. Swagger/GraphiQL inline <style>
// generation) rather than a full CSS block.
func CSSVariables(p ThemePalette) map[string]string {
	out := make(map[string]string, len(cssVarOrder))
	for _, v := range cssVarOrder {
		out["theme-"+v.name] = v.value(p)
	}
	return out
}

// CSSBlock renders a ThemePalette as the body of a CSS custom-property
// declaration block (one "--theme-x: #hex;" line per property, indented
// two spaces), suitable for embedding inside a selector such as
// ":root", "html.theme-dark", or ".swagger-ui.theme-dark".
func CSSBlock(p ThemePalette) string {
	var b strings.Builder
	for _, v := range cssVarOrder {
		fmt.Fprintf(&b, "  --theme-%s: %s;\n", v.name, v.value(p))
	}
	return b.String()
}

// PaletteCSS renders unlayered vendor theme variables for a selector.
func PaletteCSS(selector string, dark, light ThemePalette) string {
	var b strings.Builder
	for _, item := range []struct {
		selector string
		palette  ThemePalette
	}{{"html.theme-dark " + selector + ", html.theme-auto " + selector, dark}, {"html.theme-light " + selector, light}} {
		b.WriteString(item.selector + " {\n")
		b.WriteString(CSSBlock(item.palette))
		fmt.Fprintf(&b, "  --text-color: %s;\n  --bg-color: %s;\n  --surface-alt-color: %s;\n  --border-color: %s;\n  --primary-color: %s;\n", item.palette.Foreground, item.palette.Background, item.palette.SurfaceAlt, item.palette.Border, item.palette.Primary)
		b.WriteString("  color: var(--text-color);\n  background-color: var(--bg-color);\n}\n")
	}
	return b.String()
}

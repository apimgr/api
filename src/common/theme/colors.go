// Package theme defines the single canonical color palette shared by every
// surface of the project - WebUI CSS, Swagger, GraphiQL, TUI, CLI, and GUI.
// Colors are defined ONCE here; every other package must derive its colors
// from ThemePaletteDark/ThemePaletteLight rather than hardcoding hex values.
package theme

// ThemePalette holds one complete set of themed colors as hex strings
// (e.g. "#1a1b26"), suitable for direct use as CSS custom property values,
// lipgloss.Color literals, or ANSI-mapped terminal colors.
type ThemePalette struct {
	Background string `json:"background"`
	Foreground string `json:"foreground"`
	Primary    string `json:"primary"`
	Secondary  string `json:"secondary"`
	Accent     string `json:"accent"`
	Success    string `json:"success"`
	Warning    string `json:"warning"`
	Error      string `json:"error"`
	Info       string `json:"info"`
	Surface    string `json:"surface"`
	SurfaceAlt string `json:"surface_alt"`
	Border     string `json:"border"`
	Muted      string `json:"muted"`
}

// ThemePaletteDark is the default palette (WCAG AA compliant against
// Background/Surface) used when no theme preference is set.
var ThemePaletteDark = ThemePalette{
	Background: "#282a36", Foreground: "#f8f8f2",
	Primary: "#e0c7ff", Secondary: "#50fa7b", Accent: "#ffb3d9",
	Success: "#50fa7b", Warning: "#ffb86c", Error: "#ffb3b3", Info: "#8be9fd",
	Surface: "#2b2d3a", SurfaceAlt: "#21222c", Border: "#959bad", Muted: "#b8c0e0",
}

// ThemePaletteLight is the light-mode palette (WCAG AA compliant against
// Background/Surface).
var ThemePaletteLight = ThemePalette{
	Background: "#ffffff", Foreground: "#1f2328",
	Primary: "#0969da", Secondary: "#1a7f37", Accent: "#8250df",
	Success: "#1a7f37", Warning: "#7d4e00", Error: "#d1242f", Info: "#0969da",
	Surface: "#ffffff", SurfaceAlt: "#f6f8fa", Border: "#818b98", Muted: "#59636e",
}

// GetThemePalette resolves a theme mode string ("dark", "light", or "auto")
// to a concrete ThemePalette. "auto" resolves via IsSystemDarkTheme(), which
// callers on CLI/TUI/GUI surfaces use to follow the OS preference; web CSS
// handles "auto" itself via a prefers-color-scheme media query instead of
// calling this function. Any unrecognized mode falls back to the dark
// palette, matching the project-wide "default to dark" rule.
func GetThemePalette(themeMode string) ThemePalette {
	switch themeMode {
	case "light":
		return ThemePaletteLight
	case "auto":
		if IsSystemDarkTheme() {
			return ThemePaletteDark
		}
		return ThemePaletteLight
	case "dark":
		return ThemePaletteDark
	default:
		return ThemePaletteDark
	}
}

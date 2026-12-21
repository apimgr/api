package swagger

import (
	"reflect"
	"strings"
	"testing"

	"github.com/apimgr/api/src/common/theme"
)

func TestUIAssetsArePinnedLocalFiles(t *testing.T) {
	wantJS := []string{
		"/static/vendor/swagger-ui/swagger-ui-bundle.js",
		"/static/vendor/swagger-ui/swagger-ui-standalone-preset.js",
		"/static/js/docs-swagger.js",
	}
	gotCSS := UIStylesheets()
	if len(gotCSS) != 2 || gotCSS[0] != "/static/vendor/swagger-ui/swagger-ui.css" || !strings.HasPrefix(gotCSS[1], "/static/css/swagger-theme.css?v=") {
		t.Fatalf("UIStylesheets() = %v, want pinned vendor and content-stamped generated theme", gotCSS)
	}
	if got := UIScripts(); !reflect.DeepEqual(got, wantJS) {
		t.Fatalf("UIScripts() = %v, want %v", got, wantJS)
	}
}

func TestThemeCSSUsesCanonicalPalette(t *testing.T) {
	css := ThemeCSS()
	if !strings.Contains(css, "--theme-background: "+theme.ThemePaletteDark.Background) || !strings.Contains(css, "--theme-background: "+theme.ThemePaletteLight.Background) {
		t.Fatalf("ThemeCSS() does not contain both canonical backgrounds: %s", css)
	}
	if strings.Contains(css, "@layer") {
		t.Fatal("documentation theme CSS must be unlayered")
	}
	for _, required := range []string{".swagger-ui.theme-dark .topbar", ".swagger-ui.theme-light .opblock.opblock-get", ".opblock.opblock-post", ".opblock.opblock-put", ".opblock.opblock-delete", "input,", "textarea,", "select", ".btn {", "prefers-color-scheme: light", ".swagger-ui:not(.theme-dark):not(.theme-light)"} {
		if !strings.Contains(css, required) {
			t.Errorf("ThemeCSS() missing required Swagger rule %q", required)
		}
	}
}

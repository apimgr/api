package graphql

import (
	"reflect"
	"strings"
	"testing"

	"github.com/apimgr/api/src/common/theme"
)

func TestUIAssetsArePinnedLocalFiles(t *testing.T) {
	wantJS := []string{
		"/static/vendor/graphiql/react.production.min.js",
		"/static/vendor/graphiql/react-dom.production.min.js",
		"/static/vendor/graphiql/graphiql.min.js",
		"/static/js/docs-graphql.js",
	}
	gotCSS := UIStylesheets()
	if len(gotCSS) != 2 || gotCSS[0] != "/static/vendor/graphiql/graphiql.min.css" || !strings.HasPrefix(gotCSS[1], "/static/css/graphql-theme.css?v=") {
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
	for _, required := range []string{".CodeMirror {", ".CodeMirror-gutters", ".result-window", ".execute-button", ".toolbar-button", "prefers-color-scheme: light", ".graphiql-container:not(.theme-dark):not(.theme-light)"} {
		if !strings.Contains(css, required) {
			t.Errorf("ThemeCSS() missing required GraphiQL rule %q", required)
		}
	}
}

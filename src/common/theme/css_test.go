package theme

import (
	"strings"
	"testing"
)

func TestRuntimeCSSIncludesDurationsAndThemeAccent(t *testing.T) {
	css := RuntimeCSS(3, 5, "#111111")
	for _, value := range []string{"--toast-duration: 3s", "--toast-duration-warning: 5s", "html.theme-light", "--color-primary:", "--color-primary-bg:"} {
		if !strings.Contains(css, value) {
			t.Errorf("RuntimeCSS() missing %q: %s", value, css)
		}
	}
	if strings.Contains(RuntimeCSS(0, 0, ""), "--color-primary:") {
		t.Fatal("RuntimeCSS() emitted accent variables without a valid accent")
	}
}

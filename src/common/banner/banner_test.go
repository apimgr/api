package banner

import (
	"bytes"
	"strings"
	"testing"

	"github.com/apimgr/api/src/common/display"
	"github.com/mattn/go-runewidth"
)

func TestPrintStartupUsesPlainTextForDumbTerminal(t *testing.T) {
	var out bytes.Buffer
	if err := PrintStartup(BannerConfig{
		AppName: "api", Version: "1.2.3", AppMode: "production",
		URLs: []string{"http://localhost:8080"}, Writer: &out, Lang: "en",
		Emojis: true, Terminal: display.DisplayEnv{IsTerminal: true, TerminalType: "dumb", Cols: 100},
	}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Contains(got, "🚀") || strings.Contains(got, "\x1b[") {
		t.Fatalf("dumb terminal banner contains display control or emoji: %q", got)
	}
	if !strings.Contains(got, "api v1.2.3") || !strings.Contains(got, "http://localhost:8080") {
		t.Fatalf("plain banner missing required content: %q", got)
	}
}

func TestPrintStartupSelectsWidthVariants(t *testing.T) {
	for _, test := range []struct {
		width int
		want  string
		avoid string
	}{
		{80, "╭", ""},
		{60, "🚀", "╭"},
		{40, "api 1.2.3", "🚀"},
		{39, "api localhost:8080", "🚀"},
	} {
		var out bytes.Buffer
		if err := PrintStartup(BannerConfig{
			AppName: "api", Version: "1.2.3", AppMode: "production",
			URLs: []string{"http://localhost:8080"}, Writer: &out, Lang: "en", Emojis: true,
			Terminal: display.DisplayEnv{IsTerminal: true, Cols: test.width},
		}); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		if !strings.Contains(got, test.want) || (test.avoid != "" && strings.Contains(got, test.avoid)) {
			t.Fatalf("width %d output %q does not match variant", test.width, got)
		}
	}
}

func TestPrintStartupKeepsFirstRunTokenContiguousAcrossWidths(t *testing.T) {
	token := "adm_12345678901234567890123456789012"
	for _, test := range []struct {
		name  string
		width int
		plain bool
		small bool
		urls  []string
	}{
		{name: "plain", width: 100, plain: true},
		{name: "boxed", width: 80},
		{name: "large", width: 60},
		{name: "large widest", width: 79},
		{name: "medium", width: 40},
		{name: "small narrow", width: 20, small: true},
		{name: "small wide", width: 39, small: true},
		{name: "box fallback for long URL", width: 80, urls: []string{"https://example.test/" + strings.Repeat("segment", 20)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := PrintStartup(BannerConfig{
				AppName: "api", Version: "1.2.3", AppMode: "production",
				URLs: bannerTestURLs(test.urls), StartupTime: "startup-marker", AdminToken: token,
				Writer: &out, Lang: "en", Emojis: !test.plain,
				Terminal: display.DisplayEnv{IsTerminal: !test.plain, Cols: test.width},
			}); err != nil {
				t.Fatal(err)
			}
			got := out.String()
			if strings.Count(got, token) != 1 {
				t.Fatalf("banner token count = %d in %q", strings.Count(got, token), got)
			}
			for _, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
				if strings.HasPrefix(line, "╭") || strings.HasPrefix(line, "│") || strings.HasPrefix(line, "╰") {
					if gotWidth := runewidth.StringWidth(line); gotWidth > test.width {
						t.Fatalf("boxed banner line width %d exceeds terminal width %d: %q", gotWidth, test.width, line)
					}
				}
			}
			lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
			tokenLineIndex := -1
			for index, line := range lines {
				if strings.Contains(line, token) {
					tokenLineIndex = index
					if test.small {
						if strings.TrimSpace(line) != token {
							t.Fatalf("small banner token line is not bare: %q", line)
						}
					} else if !strings.Contains(line, "token: "+token+" (shown once)") {
						t.Fatalf("banner token line is not exact: %q", line)
					}
				}
			}
			if tokenLineIndex < 0 {
				t.Fatalf("banner has no token row: %q", got)
			}
			lastURLLineIndex := -1
			for index, line := range lines {
				for _, address := range bannerTestURLs(test.urls) {
					if strings.Contains(line, hostPort(address)) {
						lastURLLineIndex = index
					}
				}
			}
			if tokenLineIndex <= lastURLLineIndex {
				t.Fatalf("token row at line %d does not follow the final URL row at line %d: %q", tokenLineIndex+1, lastURLLineIndex+1, got)
			}
			for index, line := range lines {
				if strings.Contains(line, "startup-marker") && tokenLineIndex+1 != index {
					t.Fatalf("token row at line %d is not immediately before startup row at line %d: %q", tokenLineIndex+1, index+1, got)
				}
			}
		})
	}
}

func bannerTestURLs(urls []string) []string {
	if len(urls) != 0 {
		return urls
	}
	return []string{"http://localhost:8080"}
}

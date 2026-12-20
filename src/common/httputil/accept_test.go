package httputil

import (
	"net/http/httptest"
	"testing"
)

func TestRFC9110Section125AcceptsMediaTypeUsesExactParsedRangesAndQuality(t *testing.T) {
	tests := []struct {
		name   string
		fields []string
		media  string
		want   bool
	}{
		{name: "exact type ignores parameters", fields: []string{"Application/JSON; charset=utf-8"}, media: "application/json", want: true},
		{name: "positive quality", fields: []string{"text/plain;q=0.125"}, media: "text/plain", want: true},
		{name: "maximum quality with three digits", fields: []string{"text/plain;q=1.000"}, media: "text/plain", want: true},
		{name: "quality one with empty fraction", fields: []string{"text/plain;q=1."}, media: "text/plain", want: true},
		{name: "quoted comma parameter", fields: []string{`text/plain; note="one,two"; q=0.5`}, media: "text/plain", want: true},
		{name: "quality zero is absent", fields: []string{"application/json;q=0, text/plain"}, media: "application/json"},
		{name: "quality zero with decimals is absent", fields: []string{"application/json;q=0.000"}, media: "application/json"},
		{name: "wildcard is not exact", fields: []string{"*/*"}, media: "application/json"},
		{name: "substring type is not exact", fields: []string{"application/jsonp, application/json-seq"}, media: "application/json"},
		{name: "invalid quality is ignored", fields: []string{"application/json;q=1.001"}, media: "application/json"},
		{name: "quality above one is invalid", fields: []string{"application/json;q=2"}, media: "application/json"},
		{name: "negative quality is invalid", fields: []string{"application/json;q=-0.1"}, media: "application/json"},
		{name: "exponent quality is invalid", fields: []string{"application/json;q=0.5e0"}, media: "application/json"},
		{name: "non-numeric quality is invalid", fields: []string{"application/json;q=high"}, media: "application/json"},
		{name: "too many quality digits are invalid", fields: []string{"application/json;q=0.0000"}, media: "application/json"},
		{name: "duplicate quality parameter is invalid", fields: []string{"application/json;q=0.5;q=0.7"}, media: "application/json"},
		{name: "invalid member does not hide a later exact member", fields: []string{"application/json;q=2, application/json;q=0.5"}, media: "application/json", want: true},
		{name: "invalid range does not hide a later range", fields: []string{"application/json;broken, text/plain"}, media: "text/plain", want: true},
		{name: "empty member does not hide a later range", fields: []string{"application/json,,text/plain"}, media: "text/plain", want: true},
		{name: "unterminated quoted parameter consumes remaining members", fields: []string{`application/json; note="unclosed, text/plain`}, media: "text/plain"},
		{name: "separate field values combine", fields: []string{"application/xml", "application/json"}, media: "application/json", want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest("GET", "/", nil)
			for _, field := range test.fields {
				request.Header.Add("Accept", field)
			}
			if got := AcceptsMediaType(request, test.media); got != test.want {
				t.Fatalf("AcceptsMediaType(%q) = %t, want %t", test.media, got, test.want)
			}
		})
	}
}

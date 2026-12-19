package server

import "testing"

func TestRFC9110Section72RequestAuthoritySyntax(t *testing.T) {
	for _, authority := range []string{"example.test", "example.test:8080", "localhost", "192.0.2.10", "[2001:db8::1]:443", "[v1.example]", "ex%61mple.test"} {
		t.Run("valid/"+authority, func(t *testing.T) {
			if !validRequestAuthority(authority) {
				t.Fatalf("validRequestAuthority(%q) = false", authority)
			}
		})
	}
	for _, authority := range []string{"", "example.test:invalid", "user@example.test", "example.test/path", "example.test?query", "example.test#fragment", "example test", "bad%escape", "[v.example]"} {
		t.Run("invalid/"+authority, func(t *testing.T) {
			if validRequestAuthority(authority) {
				t.Fatalf("validRequestAuthority(%q) = true", authority)
			}
		})
	}
}

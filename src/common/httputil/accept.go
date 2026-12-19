package httputil

import (
	"mime"
	"net/http"
	"strconv"
	"strings"
)

// AcceptsMediaType reports whether Accept contains the exact media type with
// a valid, nonzero quality value. Media parameters do not affect the match.
func AcceptsMediaType(request *http.Request, expected string) bool {
	if request == nil {
		return false
	}
	expected, _, err := mime.ParseMediaType(expected)
	if err != nil {
		return false
	}
	for _, field := range request.Header.Values("Accept") {
		for _, candidate := range splitMediaRanges(field) {
			mediaType, parameters, err := mime.ParseMediaType(strings.TrimSpace(candidate))
			if err != nil || !strings.EqualFold(mediaType, expected) {
				continue
			}
			if quality, exists := parameters["q"]; exists && !validQuality(quality) {
				continue
			}
			if quality, exists := parameters["q"]; exists && quality == "0" {
				continue
			}
			if quality, exists := parameters["q"]; exists {
				value, err := strconv.ParseFloat(quality, 64)
				if err != nil || value == 0 {
					continue
				}
			}
			return true
		}
	}
	return false
}

func splitMediaRanges(field string) []string {
	var ranges []string
	start := 0
	quoted := false
	escaped := false
	for index, character := range field {
		if escaped {
			escaped = false
			continue
		}
		if quoted && character == '\\' {
			escaped = true
			continue
		}
		if character == '"' {
			quoted = !quoted
			continue
		}
		if character == ',' && !quoted {
			ranges = append(ranges, field[start:index])
			start = index + 1
		}
	}
	return append(ranges, field[start:])
}

func validQuality(raw string) bool {
	whole, fraction, hasFraction := strings.Cut(raw, ".")
	if hasFraction && len(fraction) > 3 {
		return false
	}
	switch whole {
	case "0":
		for _, digit := range fraction {
			if digit < '0' || digit > '9' {
				return false
			}
		}
		return true
	case "1":
		for _, digit := range fraction {
			if digit != '0' {
				return false
			}
		}
		return true
	default:
		return false
	}
}

package server

import (
	"net"
	"net/http"
	"strings"
)

func requestHostValidationMiddleware(next http.Handler) http.Handler {
	return requestHostValidationMiddlewareWithDefaultTLSHost("")(next)
}

func requestHostValidationMiddlewareWithDefaultTLSHost(defaultTLSHost string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !validRequestAuthority(r.Host) || r.ProtoMajor == 2 && conflictingHTTP2Host(r) {
				http.Error(w, "invalid Host header", http.StatusBadRequest)
				return
			}
			if requestAuthorityMismatchesTLS(r, defaultTLSHost) {
				http.Error(w, http.StatusText(http.StatusMisdirectedRequest), http.StatusMisdirectedRequest)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func requestAuthorityMismatchesTLS(r *http.Request, defaultTLSHost string) bool {
	if r.TLS == nil || r.URL.Scheme != "" && !strings.EqualFold(r.URL.Scheme, "https") {
		return false
	}
	authority := r.Host
	if r.URL.IsAbs() {
		authority = r.URL.Host
	}
	targetHost := requestAuthorityHostname(authority)
	if targetHost == "" {
		return true
	}
	serverName := r.TLS.ServerName
	if serverName == "" {
		serverName = defaultTLSHost
	}
	return serverName == "" || !strings.EqualFold(strings.TrimSuffix(targetHost, "."), strings.TrimSuffix(serverName, "."))
}

func requestAuthorityHostname(authority string) string {
	if strings.HasPrefix(authority, "[") {
		end := strings.IndexByte(authority, ']')
		if end <= 1 {
			return ""
		}
		return authority[1:end]
	}
	if separator := strings.LastIndexByte(authority, ':'); separator >= 0 {
		return authority[:separator]
	}
	return authority
}

func conflictingHTTP2Host(r *http.Request) bool {
	field := r.Header.Get("Host")
	return field != "" && !strings.EqualFold(field, r.Host)
}

func validRequestAuthority(authority string) bool {
	if authority == "" || strings.TrimSpace(authority) != authority {
		return false
	}
	var host, port string
	if authority[0] == '[' {
		end := strings.IndexByte(authority, ']')
		if end < 0 || !validIPLiteral(authority[1:end]) {
			return false
		}
		host = authority[1:end]
		remainder := authority[end+1:]
		if remainder != "" {
			if remainder[0] != ':' {
				return false
			}
			port = remainder[1:]
		}
	} else {
		if strings.Count(authority, ":") > 1 {
			return false
		}
		if separator := strings.LastIndexByte(authority, ':'); separator >= 0 {
			host = authority[:separator]
			port = authority[separator+1:]
		} else {
			host = authority
		}
		if !validRegName(host) {
			return false
		}
	}
	return host != "" && validRequestPort(port)
}

func validIPLiteral(literal string) bool {
	if strings.Contains(literal, ":") {
		return net.ParseIP(literal) != nil
	}
	if len(literal) < 4 || (literal[0] != 'v' && literal[0] != 'V') {
		return false
	}
	dot := strings.IndexByte(literal, '.')
	if dot < 2 || dot == len(literal)-1 {
		return false
	}
	for _, character := range literal[1:dot] {
		if !isHex(character) {
			return false
		}
	}
	for _, character := range literal[dot+1:] {
		if !isUnreserved(character) && !isSubDelimiter(character) && character != ':' {
			return false
		}
	}
	return true
}

func validRegName(host string) bool {
	for index := 0; index < len(host); index++ {
		character := rune(host[index])
		if isUnreserved(character) || isSubDelimiter(character) {
			continue
		}
		if character == '%' && index+2 < len(host) && isHex(rune(host[index+1])) && isHex(rune(host[index+2])) {
			index += 2
			continue
		}
		return false
	}
	return host != ""
}

func validRequestPort(port string) bool {
	for _, character := range port {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

func isUnreserved(character rune) bool {
	return character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || strings.ContainsRune("-._~", character)
}

func isSubDelimiter(character rune) bool {
	return strings.ContainsRune("!$&'()*+,;=", character)
}

func isHex(character rune) bool {
	return character >= '0' && character <= '9' || character >= 'a' && character <= 'f' || character >= 'A' && character <= 'F'
}

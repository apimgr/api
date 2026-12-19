package server

import (
	"errors"
	"net/http"

	"github.com/apimgr/api/src/database"
	"github.com/apimgr/api/src/paths"
)

func setBearerUnauthorizedChallenge(w http.ResponseWriter, token string, err error) {
	challenge := `Bearer realm="` + paths.ProjectName + `"`
	if token != "" && errors.Is(err, database.ErrInvalidOwnerToken) {
		challenge += `, error="invalid_token"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
}

func setBearerInsufficientScopeChallenge(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
}

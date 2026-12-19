package server

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"
)

type headAwareRouter struct {
	*chi.Mux
}

func (router headAwareRouter) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodHead {
		router.Mux.ServeHTTP(w, request)
		return
	}

	routeContext := chi.NewRouteContext()
	routeContext.RouteMethod = http.MethodGet
	request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
	router.Mux.ServeHTTP(w, request)
}

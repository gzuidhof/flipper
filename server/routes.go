package server

import (
	"net/http"

	"github.com/gzuidhof/flipper/buildinfo"
	"github.com/gzuidhof/flipper/view/template"
)

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})
	s.mux.HandleFunc("GET /v1/version", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(buildinfo.Version()))
	})

	staticHandler := http.FileServerFS(s.staticFS)

	s.mux.Handle("GET /static/{path...}", http.StripPrefix("/static/", withAssetCaching(staticHandler)))
	s.mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		err := template.RenderTemplateHTML(s.template.HomePage(), w, template.HomePageData{})
		if err != nil {
			s.writeInternalError(w, err)
			return
		}
	}))

	for _, register := range s.routes {
		register(s.mux, s.template)
	}

	// 404 handler
	// s.mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
	// 	w.WriteHeader(http.StatusNotFound)
	// 	w.Write([]byte("not found"))
	// })
}

// withAssetCaching lets browsers keep versioned asset URLs (see template.Engine.WithAssets) for a long time, as a
// new version gets a new URL. Other requests for assets are revalidated every time.
func withAssetCaching(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("v") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}

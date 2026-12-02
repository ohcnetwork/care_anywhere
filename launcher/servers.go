package main

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3afero"
	"github.com/spf13/afero"
)

// startRedis runs a Redis-compatible server inside the launcher for Django's cache and Celery.
// ponytail: in memory, so queued tasks and cached values are lost when CARE Anywhere stops;
// bundle Valkey/Redis if that matters.
func (l *launcher) startRedis(s *service) error {
	m := miniredis.NewMiniRedis()
	if err := m.StartAddr(fmt.Sprintf("127.0.0.1:%d", s.Port)); err != nil {
		return err
	}
	// miniredis only expires keys when told time has passed.
	ticker := time.NewTicker(time.Second)
	go func() {
		for range ticker.C {
			m.FastForward(time.Second)
		}
	}()
	s.check = tcpCheck(s.Port)
	s.stop = func() { ticker.Stop(); m.Close() }
	return nil
}

// startS3 runs an S3-compatible server inside the launcher, storing files in the data folder.
// Requests from other devices need a valid presigned URL (see guardS3).
func (l *launcher) startS3(s *service) error {
	dir := filepath.Join(l.data, "files")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	backend, err := s3afero.MultiBucket(afero.NewBasePathFs(afero.NewOsFs(), dir))
	if err != nil {
		return err
	}
	faker := gofakes3.New(backend, gofakes3.WithAutoBucket(true), gofakes3.WithInsecureCORS())
	return l.listen(s, l.guardS3(faker.Server()))
}

// startWeb serves CARE's frontend and forwards API requests to Django, so the browser sees one origin.
func (l *launcher) startWeb(s *service) error {
	api, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", l.port+1))
	proxy := httputil.NewSingleHostReverseProxy(api)
	dist := filepath.Join(l.root, "app", "web")
	files := http.FileServer(http.Dir(dist))

	mux := http.NewServeMux()
	for _, prefix := range []string{"/api/", "/admin/", "/staticfiles/", "/health/"} {
		mux.Handle(prefix, proxy)
	}
	mux.HandleFunc("/runtime-env.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprintf(w, "window.__CARE_RUNTIME_ENV__ = {REACT_CARE_API_URL: %q};\n", "http://"+r.Host)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Single-page app: unknown paths get index.html.
		if _, err := os.Stat(filepath.Join(dist, filepath.FromSlash(r.URL.Path))); err != nil || r.URL.Path == "/" {
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFile(w, r, filepath.Join(dist, "index.html"))
			return
		}
		files.ServeHTTP(w, r)
	})
	if err := l.listen(s, mux); err != nil {
		return err
	}
	l.mu.Lock()
	l.sharedPort = l.port
	l.mu.Unlock()
	if l.getSettings().NetworkName != "" {
		// Also serve on port 80, so other devices can open plain http://<name>.local. Linux only
		// lets root use ports below 1024, and another web server may hold it: then CARE stays on
		// its own port.
		if ln, err := net.Listen("tcp", ":80"); err != nil {
			log.Printf("port 80 unavailable, sharing CARE on port %d: %v", l.port, err)
		} else {
			srv := &http.Server{Handler: mux, ReadHeaderTimeout: 30 * time.Second}
			go srv.Serve(ln)
			stopMain := s.stop
			s.stop = func() { srv.Close(); stopMain() }
			l.mu.Lock()
			l.sharedPort = 80
			l.mu.Unlock()
		}
	}
	s.check = httpCheck(fmt.Sprintf("http://127.0.0.1:%d/", s.Port))
	return nil
}

// listen serves handler on the service's port: this computer only, or the local network too
// when a network name is set.
func (l *launcher) listen(s *service, handler http.Handler) error {
	ln, err := net.Listen("tcp", l.listenAddr(s.Port))
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 30 * time.Second}
	go srv.Serve(ln)
	if s.check == nil {
		s.check = tcpCheck(s.Port)
	}
	s.stop = func() { srv.Close() }
	return nil
}

// localOnly rejects requests whose Host isn't this machine, against DNS-rebinding pages.
func localOnly(port int, next http.Handler) http.Handler {
	allowed := map[string]bool{
		fmt.Sprintf("127.0.0.1:%d", port): true,
		fmt.Sprintf("localhost:%d", port): true,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed[strings.ToLower(r.Host)] {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

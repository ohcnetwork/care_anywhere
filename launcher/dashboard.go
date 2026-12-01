package main

import (
	"bufio"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"time"
)

//go:embed ui
var ui embed.FS

type serviceStatus struct {
	*service
	State  string `json:"state"`
	Detail string `json:"detail"`
}

type status struct {
	Ready    bool            `json:"ready"`
	Stopping bool            `json:"stopping"`
	CareURL  string          `json:"careUrl"`
	DataDir  string          `json:"dataDir"`
	Username string          `json:"username"`
	Password string          `json:"password"`
	Services []serviceStatus `json:"services"`
}

func (l *launcher) status() status {
	st := status{
		Ready:    true,
		Stopping: l.isStopping(),
		CareURL:  fmt.Sprintf("http://127.0.0.1:%d", l.port),
		DataDir:  l.data,
		Username: "admin",
		Password: l.secrets.AdminPassword,
	}
	for _, s := range l.services {
		state, detail := s.get()
		if state != running && state != done {
			st.Ready = false
		}
		st.Services = append(st.Services, serviceStatus{s, state, detail})
	}
	return st
}

// serveDashboard starts the status page on port-1 and returns its URL.
func (l *launcher) serveDashboard() (string, error) {
	port := l.port - 1
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServerFS(mustSub(ui, "ui")))
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(l.status())
	})
	mux.HandleFunc("GET /api/logs/{key}", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("key")
		if !l.hasLog(key) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		for _, line := range tail(l.logPath(key), 80) {
			fmt.Fprintln(w, line)
		}
	})
	mux.HandleFunc("POST /api/stop", func(w http.ResponseWriter, r *http.Request) {
		// A custom header can't be sent cross-site without a preflight we never allow.
		if r.Header.Get("X-Care-Anywhere") != "1" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		l.quitOnce.Do(func() { close(l.quit) })
		w.WriteHeader(http.StatusAccepted)
	})
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return "", err
	}
	srv := &http.Server{Handler: localOnly(port, mux), ReadHeaderTimeout: 30 * time.Second}
	go srv.Serve(ln)
	return fmt.Sprintf("http://127.0.0.1:%d", port), nil
}

// tail returns the last n lines of a file, or nothing if it doesn't exist.
// ponytail: reads the whole log; seek from the end if logs get large.
func tail(path string, n int) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > n {
			lines = lines[1:]
		}
	}
	return lines
}

// hasLog limits the logs endpoint to the launcher's own log files.
func (l *launcher) hasLog(key string) bool {
	if key == "launcher" || key == "postgres-server" {
		return true
	}
	for _, s := range l.services {
		if s.Key == key {
			return true
		}
	}
	return false
}

func mustSub(f fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

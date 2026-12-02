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
	"strings"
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
	Ready      bool            `json:"ready"`
	Stopping   bool            `json:"stopping"`
	Restarting bool            `json:"restarting"`
	CareURL    string          `json:"careUrl"`
	LocalURL   string          `json:"localUrl"`
	DataDir    string          `json:"dataDir"`
	Username   string          `json:"username"`
	Password   string          `json:"password"`
	BackupKey  string          `json:"backupKey"`
	Restore    restoreStatus   `json:"restore"`
	Settings   settings        `json:"settings"`
	BackupDays int             `json:"backupKeepCount"`
	Services   []serviceStatus `json:"services"`
}

func (l *launcher) status() status {
	l.mu.Lock()
	stopping, restarting := l.stopping && !l.restarting, l.restarting
	l.mu.Unlock()
	st := status{
		Ready:      true,
		Stopping:   stopping,
		Restarting: restarting,
		CareURL:    l.careURL(),
		LocalURL:   fmt.Sprintf("http://127.0.0.1:%d", l.port),
		DataDir:    l.data,
		Username:   "admin",
		Password:   l.secrets.AdminPassword,
		BackupKey:  l.secrets.BackupKey,
		Restore:    l.restoreStatus(),
		Settings:   l.getSettings(),
		BackupDays: backupsKept,
	}
	for _, s := range l.services {
		state, detail := s.get()
		if state != running && state != done && state != off {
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
		l.quitOnce.Do(func() { close(l.quit) })
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("POST /api/settings", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			NetworkName *string `json:"network_name"`
			BackupDir   *string `json:"backup_dir"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			replyError(w, err)
			return
		}
		restart := false
		if req.NetworkName != nil {
			name, err := normalizeName(*req.NetworkName)
			if err != nil {
				replyError(w, err)
				return
			}
			restart = name != l.getSettings().NetworkName
			*req.NetworkName = name
		}
		if req.BackupDir != nil && *req.BackupDir != "" {
			if err := checkWritable(*req.BackupDir); err != nil {
				replyError(w, err)
				return
			}
		}
		err := l.updateSettings(func(s *settings) {
			if req.NetworkName != nil {
				s.NetworkName = *req.NetworkName
			}
			if req.BackupDir != nil {
				s.BackupDir = *req.BackupDir
			}
		})
		if err != nil {
			replyError(w, err)
			return
		}
		if restart {
			go l.restart(nil)
		}
		reply(w, map[string]bool{"restarting": restart})
	})
	mux.HandleFunc("POST /api/backup", func(w http.ResponseWriter, r *http.Request) {
		path, err := l.backup()
		if err != nil {
			replyError(w, err)
			return
		}
		reply(w, map[string]string{"file": path})
	})
	mux.HandleFunc("POST /api/restore", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ File, Key string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			replyError(w, err)
			return
		}
		if err := l.startRestore(req.File, strings.TrimSpace(req.Key)); err != nil {
			replyError(w, err)
			return
		}
		reply(w, map[string]bool{"started": true})
	})
	mux.HandleFunc("POST /api/choose-file", func(w http.ResponseWriter, r *http.Request) {
		file, err := choosePath(true)
		if err != nil {
			replyError(w, err)
			return
		}
		reply(w, map[string]string{"file": file})
	})
	mux.HandleFunc("POST /api/choose-folder", func(w http.ResponseWriter, r *http.Request) {
		dir, err := choosePath(false)
		if err != nil {
			replyError(w, err)
			return
		}
		reply(w, map[string]string{"dir": dir})
	})
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return "", err
	}
	srv := &http.Server{Handler: localOnly(port, sameSiteWrites(mux)), ReadHeaderTimeout: 30 * time.Second}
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
	if key == "launcher" || key == "postgres-server" || key == "restore" {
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

// sameSiteWrites requires a custom header on every POST: other websites can't send one without
// a CORS preflight, which the dashboard never allows.
func sameSiteWrites(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.Header.Get("X-Care-Anywhere") != "1" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func replyError(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

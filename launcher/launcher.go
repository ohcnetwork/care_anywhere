package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"filippo.io/age"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Service states shown on the dashboard.
const (
	waiting  = "waiting"
	starting = "starting"
	running  = "running"
	done     = "done"
	failed   = "failed"
	stopped  = "stopped"
	off      = "off"
)

type service struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	About string `json:"about"`
	Port  int    `json:"port,omitempty"`

	mu     sync.Mutex
	state  string
	detail string

	cmd    *exec.Cmd
	exited chan struct{} // closed when cmd exits
	check  func() error  // nil when healthy; nil func means "alive is healthy"
	stop   func()        // for services that are not a child process
}

func (s *service) set(state, detail string) {
	s.mu.Lock()
	s.state, s.detail = state, detail
	s.mu.Unlock()
	if state == failed {
		log.Printf("%s: %s", s.Name, detail)
	}
}

func (s *service) get() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state, s.detail
}

type secrets struct {
	DjangoSecret  string `json:"django_secret"`
	DBPassword    string `json:"db_password"`
	S3Key         string `json:"s3_key"`
	S3Secret      string `json:"s3_secret"`
	AdminPassword string `json:"admin_password"`
	JWKS          string `json:"jwks"`
	BackupKey     string `json:"backup_key"` // age post-quantum (ML-KEM + X25519) identity that backups are encrypted to
}

type launcher struct {
	root, data string
	port       int
	python     string
	pgBin      string
	core       string
	secrets    secrets
	env        []string
	services   []*service
	quit       chan struct{}
	quitOnce   sync.Once
	stopping   bool
	restarting bool
	gen        int // changes on every stop, so per-run loops know to exit
	sharedPort int // port other devices open CARE on: 80 when it was free, else port
	settings   settings
	backupMu   sync.Mutex
	restoreSt  restoreStatus
	mu         sync.Mutex
}

func newLauncher(root, data string, port int) (*launcher, error) {
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	l := &launcher{
		root:   root,
		data:   data,
		port:   port,
		python: filepath.Join(root, "python", "bin", "python3"),
		pgBin:  filepath.Join(root, "postgres", "bin"),
		core:   filepath.Join(root, "app", "core"),
		quit:   make(chan struct{}),
	}
	if runtime.GOOS == "windows" {
		l.python = filepath.Join(root, "python", "python.exe")
	}
	for _, p := range []string{l.python, filepath.Join(l.pgBin, "pg_ctl"+exe), l.core} {
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("bundle is incomplete, missing %s", p)
		}
	}
	if err := l.loadSecrets(); err != nil {
		return nil, err
	}
	l.loadSettings()
	l.env = l.buildEnv()
	l.services = []*service{
		{Key: "redis", Name: "Cache and task queue", About: "Redis-compatible, built into the launcher", Port: port + 3},
		{Key: "s3", Name: "File storage", About: "S3-compatible, built into the launcher", Port: port + 4},
		{Key: "postgres", Name: "Database", About: "PostgreSQL", Port: port + 2},
		{Key: "setup", Name: "Database setup", About: "Migrations, roles and value sets"},
		{Key: "api", Name: "CARE API", About: "Django, served by Waitress", Port: port + 1},
		{Key: "worker", Name: "Background tasks", About: "Celery worker"},
		{Key: "beat", Name: "Scheduled tasks", About: "Celery beat"},
		{Key: "web", Name: "CARE web app", About: "CARE's frontend", Port: port},
		{Key: "mdns", Name: "Network name", About: "Announces CARE's .local name on this network (mDNS)"},
	}
	for _, s := range l.services {
		s.state = waiting
	}
	return l, nil
}

func (l *launcher) svc(key string) *service {
	for _, s := range l.services {
		if s.Key == key {
			return s
		}
	}
	panic("unknown service " + key)
}

func randomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// loadSecrets reads the keys generated on first run, or generates them.
func (l *launcher) loadSecrets() error {
	path := filepath.Join(l.data, "secrets.json")
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &l.secrets); err != nil {
			return err
		}
		if l.secrets.BackupKey != "" {
			return nil
		}
		// Installs from before encrypted backups get a backup key now.
	} else {
		l.secrets = secrets{
			DjangoSecret:  randomString(48),
			DBPassword:    randomString(24),
			S3Key:         randomString(12),
			S3Secret:      randomString(24),
			AdminPassword: randomString(12),
		}
		// Reuse core's own key generator for the JWT signing keys.
		cmd := exec.Command(l.python, "-c",
			"from care.utils.jwks.generate_jwk import generate_encoded_jwks; print(generate_encoded_jwks())")
		cmd.Env = append(os.Environ(), "PYTHONPATH="+l.pythonPath())
		hideConsole(cmd)
		out, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("generating signing keys: %w", err)
		}
		l.secrets.JWKS = strings.TrimSpace(string(out))
	}
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		return err
	}
	l.secrets.BackupKey = id.String()
	b, _ := json.MarshalIndent(l.secrets, "", "  ")
	return os.WriteFile(path, b, 0o600)
}

func (l *launcher) pythonPath() string {
	return strings.Join([]string{l.core, filepath.Join(l.root, "app", "site-packages")}, string(os.PathListSeparator))
}

func (l *launcher) buildEnv() []string {
	web := fmt.Sprintf("http://127.0.0.1:%d", l.port)
	s3 := fmt.Sprintf("http://127.0.0.1:%d", l.port+4)
	s3External := s3
	redis := fmt.Sprintf("redis://127.0.0.1:%d/0", l.port+3)
	origins := []string{web, fmt.Sprintf("http://localhost:%d", l.port)}
	if name := l.getSettings().NetworkName; name != "" {
		// Browsers on other devices load CARE and upload files through the .local name.
		origins = append(origins, fmt.Sprintf("http://%s.local", name), fmt.Sprintf("http://%s.local:%d", name, l.port))
		s3External = fmt.Sprintf("http://%s.local:%d", name, l.port+4)
	}
	originsJSON, _ := json.Marshal(origins)
	plugs, _ := json.Marshal([]map[string]string{{"name": "care_fullbleed_pdf", "package_name": "care_fullbleed_pdf"}})
	vars := map[string]string{
		"PYTHONPATH":       l.pythonPath(),
		"PYTHONUTF8":       "1",
		"PYTHONUNBUFFERED": "1",
		// The bundle is read-only in spirit (and signed on macOS): bytecode is precompiled at build.
		"PYTHONDONTWRITEBYTECODE":    "1",
		"DJANGO_SETTINGS_MODULE":     "config.settings.deployment",
		"DJANGO_SECRET_KEY":          l.secrets.DjangoSecret,
		"DJANGO_DEBUG":               "False",
		"DJANGO_SECURE_SSL_REDIRECT": "False",
		"DJANGO_SECURE_HSTS_PRELOAD": "False",
		"CSRF_TRUSTED_ORIGINS":       string(originsJSON),
		"DATABASE_URL":               fmt.Sprintf("postgres://postgres:%s@127.0.0.1:%d/postgres", l.secrets.DBPassword, l.port+2),
		"REDIS_URL":                  redis,
		"CELERY_BROKER_URL":          redis,
		"BUCKET_REGION":              "ap-south-1",
		"BUCKET_KEY":                 l.secrets.S3Key,
		"BUCKET_SECRET":              l.secrets.S3Secret,
		"BUCKET_ENDPOINT":            s3,
		"BUCKET_EXTERNAL_ENDPOINT":   s3External,
		"FILE_UPLOAD_BUCKET":         "patient-bucket",
		"FACILITY_S3_BUCKET":         "facility-bucket",
		"JWKS_BASE64":                l.secrets.JWKS,
		"ADDITIONAL_PLUGS":           string(plugs),
	}
	env := os.Environ()
	for k, v := range vars {
		env = append(env, k+"="+v)
	}
	return env
}

func (l *launcher) logPath(key string) string {
	return filepath.Join(l.data, "logs", key+".log")
}

func (l *launcher) isStopping() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stopping
}

// startAll starts each service in dependency order. A failure leaves later services waiting.
func (l *launcher) startAll() {
	steps := []struct {
		key   string
		start func(*service) error
	}{
		{"redis", l.startRedis},
		{"s3", l.startS3},
		{"postgres", l.startPostgres},
		{"setup", l.runSetup},
		{"api", l.startAPI},
		{"worker", l.startWorker},
		{"beat", l.startBeat},
		{"web", l.startWeb},
		{"mdns", l.startMDNS},
	}
	for _, step := range steps {
		if l.isStopping() {
			return
		}
		s := l.svc(step.key)
		s.set(starting, "")
		if err := step.start(s); err != nil {
			s.set(failed, err.Error())
			return
		}
		if state, _ := s.get(); state == starting {
			s.set(running, "")
		}
	}
	log.Print("CARE Anywhere is ready")
	gen := l.generation()
	go l.monitor(gen)
	go l.backupLoop(gen)
}

func (l *launcher) generation() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.gen
}

// restart stops every service and starts them again, for example to apply a new network name.
// between, when set, runs while everything is stopped. It reports false if CARE was already
// stopping or restarting.
func (l *launcher) restart(between func()) bool {
	l.mu.Lock()
	if l.restarting || l.stopping {
		l.mu.Unlock()
		return false
	}
	l.restarting = true
	l.mu.Unlock()

	l.stopAll()
	if between != nil {
		between()
	}
	for _, s := range l.services {
		s.cmd, s.exited, s.check, s.stop = nil, nil, nil, nil
		s.set(waiting, "")
	}
	l.env = l.buildEnv()
	l.mu.Lock()
	l.stopping, l.restarting = false, false
	l.mu.Unlock()
	l.startAll()
	return true
}

// monitor keeps the dashboard's view of each service current.
func (l *launcher) monitor(gen int) {
	for gen == l.generation() && !l.isStopping() {
		time.Sleep(3 * time.Second)
		for _, s := range l.services {
			state, _ := s.get()
			if state != running || s.check == nil {
				continue
			}
			if err := s.check(); err != nil && !l.isStopping() {
				s.set(failed, err.Error())
			}
		}
	}
}

// startProcess runs a child process whose output goes to the service's log file.
func (l *launcher) startProcess(s *service, name string, args ...string) error {
	f, err := os.OpenFile(l.logPath(s.Key), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.Command(name, args...)
	cmd.Dir = l.core
	cmd.Env = l.env
	cmd.Stdout, cmd.Stderr = f, f
	hideConsole(cmd)
	if err := cmd.Start(); err != nil {
		f.Close()
		return err
	}
	s.cmd, s.exited = cmd, make(chan struct{})
	go func() {
		err := cmd.Wait()
		f.Close()
		close(s.exited)
		if !l.isStopping() {
			s.set(failed, fmt.Sprintf("exited: %v (see logs)", err))
		}
	}()
	return nil
}

// runStep runs a command to completion, logging to the service's log file.
func (l *launcher) runStep(s *service, extraEnv []string, name string, args ...string) error {
	f, err := os.OpenFile(l.logPath(s.Key), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	fmt.Fprintf(f, "\n$ %s %s\n", filepath.Base(name), strings.Join(args, " "))
	cmd := exec.Command(name, args...)
	cmd.Dir = l.core
	cmd.Env = append(l.env, extraEnv...)
	cmd.Stdout, cmd.Stderr = f, f
	hideConsole(cmd)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w (see logs)", filepath.Base(name), strings.Join(args, " "), err)
	}
	return nil
}

// waitFor polls check until it passes, the process exits or the timeout runs out.
func (l *launcher) waitFor(s *service, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		err := s.check()
		if err == nil {
			return nil
		}
		if s.exited != nil {
			select {
			case <-s.exited:
				return errors.New("exited during startup (see logs)")
			default:
			}
		}
		if time.Now().After(deadline) || l.isStopping() {
			return fmt.Errorf("not ready after %s: %v", timeout, err)
		}
		time.Sleep(time.Second)
	}
}

func tcpCheck(port int) func() error {
	return func() error {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
		if err != nil {
			return err
		}
		return c.Close()
	}
}

func httpCheck(url string) func() error {
	client := &http.Client{Timeout: 10 * time.Second}
	return func() error {
		resp, err := client.Get(url)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			return fmt.Errorf("%s returned %s", url, resp.Status)
		}
		return nil
	}
}

func (l *launcher) startPostgres(s *service) error {
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	dir := filepath.Join(l.data, "postgres")
	pgCtl := filepath.Join(l.pgBin, "pg_ctl"+exe)
	if _, err := os.Stat(filepath.Join(dir, "PG_VERSION")); err != nil {
		s.set(starting, "creating the database (first run)")
		pw := filepath.Join(l.data, "pgpass.tmp")
		if err := os.WriteFile(pw, []byte(l.secrets.DBPassword), 0o600); err != nil {
			return err
		}
		err := l.runStep(s, nil, filepath.Join(l.pgBin, "initdb"+exe), "-D", dir, "-U", "postgres",
			"--pwfile="+pw, "-A", "scram-sha-256", "-E", "UTF8", "--locale=C")
		os.Remove(pw)
		if err != nil {
			return err
		}
		// Local connections only, and no Unix socket in a shared folder such as /tmp.
		conf, err := os.OpenFile(filepath.Join(dir, "postgresql.conf"), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		fmt.Fprint(conf, "\nlisten_addresses = '127.0.0.1'\nunix_socket_directories = ''\n")
		conf.Close()
	}
	s.check = tcpCheck(s.Port)
	s.stop = func() {
		_ = l.runStep(s, nil, pgCtl, "stop", "-D", dir, "-m", "fast", "-w")
	}
	// A database left running by an earlier launcher that didn't stop cleanly is reused.
	status := exec.Command(pgCtl, "status", "-D", dir)
	hideConsole(status)
	if status.Run() != nil {
		if err := l.runStep(s, nil, pgCtl, "start", "-w", "-t", "120", "-D", dir,
			"-l", l.logPath("postgres-server"), "-o", fmt.Sprintf("-p %d", s.Port)); err != nil {
			return err
		}
	}
	return l.waitFor(s, 60*time.Second)
}

func (l *launcher) runSetup(s *service) error {
	manage := func(detail string, args ...string) error {
		s.set(starting, detail)
		return l.runStep(s, nil, l.python, append([]string{"manage.py"}, args...)...)
	}
	if err := manage("applying migrations", "migrate", "--noinput"); err != nil {
		return err
	}
	if err := manage("syncing roles and permissions", "sync_permissions_roles"); err != nil {
		return err
	}
	if err := manage("syncing value sets", "sync_valueset"); err != nil {
		return err
	}
	s.set(starting, "creating the admin user")
	createAdmin := `import os
from django.contrib.auth import get_user_model
User = get_user_model()
if not User.objects.filter(username="admin").exists():
    User.objects.create_superuser("admin", "admin@care.local", os.environ["CARE_ADMIN_PASSWORD"], phone_number="+919876543210")
`
	if err := l.runStep(s, []string{"CARE_ADMIN_PASSWORD=" + l.secrets.AdminPassword},
		l.python, "manage.py", "shell", "-c", createAdmin); err != nil {
		return err
	}
	s.set(done, "")
	return nil
}

func (l *launcher) startAPI(s *service) error {
	if err := l.startProcess(s, l.python, "-m", "waitress", "--threads=8",
		fmt.Sprintf("--listen=127.0.0.1:%d", s.Port), "config.wsgi:application"); err != nil {
		return err
	}
	s.check = httpCheck(fmt.Sprintf("http://127.0.0.1:%d/health/", s.Port))
	return l.waitFor(s, 120*time.Second)
}

func (l *launcher) startWorker(s *service) error {
	// ponytail: solo pool (one task at a time) works the same on every OS; use threads if
	// background work queues up.
	from := l.logSize(s)
	// A single worker needs no gossip, mingle or heartbeat with other workers.
	if err := l.startProcess(s, l.python, "-m", "celery", "--app=config.celery_app", "worker",
		"--pool=solo", "--loglevel=info", "--without-gossip", "--without-mingle", "--without-heartbeat"); err != nil {
		return err
	}
	// Core's logging settings silence Celery's "ready." line; the consumer's connect line survives.
	return l.waitForLog(s, from, "Connected to redis")
}

func (l *launcher) startBeat(s *service) error {
	from := l.logSize(s)
	if err := l.startProcess(s, l.python, "-m", "celery", "--app=config.celery_app", "beat",
		"--loglevel=info", "--schedule="+filepath.Join(l.data, "celerybeat-schedule")); err != nil {
		return err
	}
	return l.waitForLog(s, from, "beat v")
}

func (l *launcher) logSize(s *service) int64 {
	if info, err := os.Stat(l.logPath(s.Key)); err == nil {
		return info.Size()
	}
	return 0
}

// waitForLog waits until the service logs marker after offset; after that, staying alive
// counts as healthy.
func (l *launcher) waitForLog(s *service, offset int64, marker string) error {
	s.check = func() error {
		b, err := os.ReadFile(l.logPath(s.Key))
		if err != nil || int64(len(b)) < offset || !strings.Contains(string(b[offset:]), marker) {
			return errors.New("waiting for " + strings.TrimSpace(marker))
		}
		return nil
	}
	err := l.waitFor(s, 120*time.Second)
	s.check = nil
	return err
}

// stopAll stops services in reverse order.
func (l *launcher) stopAll() {
	l.mu.Lock()
	l.stopping = true
	l.gen++
	l.mu.Unlock()
	for i := len(l.services) - 1; i >= 0; i-- {
		s := l.services[i]
		state, _ := s.get()
		if state == waiting || state == stopped || state == done {
			continue
		}
		if state == off {
			s.set(waiting, "")
			continue
		}
		if s.cmd != nil && s.exited != nil {
			stopProcess(s)
		}
		if s.stop != nil {
			s.stop()
		}
		s.set(stopped, "")
	}
}

func stopProcess(s *service) {
	select {
	case <-s.exited:
		return
	default:
	}
	// Windows has no interrupt signal for child processes, so Signal fails there and we kill.
	if s.cmd.Process.Signal(os.Interrupt) == nil {
		select {
		case <-s.exited:
			return
		case <-time.After(15 * time.Second):
		}
	}
	_ = s.cmd.Process.Kill()
	<-s.exited
}

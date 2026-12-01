package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pion/mdns/v2"
	"golang.org/x/net/ipv4"
)

// URLs made by boto3 (what CARE uses) with key TESTKEY / secret TESTSECRET.
const (
	botoGet = "http://clinic.local:27104/patient-bucket/PATIENT/abc-123?response-content-disposition=attachment%3B%20filename%3Dscan%20%281%29.pdf&X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=TESTKEY%2F20261201%2Fap-south-1%2Fs3%2Faws4_request&X-Amz-Date=20261201T164631Z&X-Amz-Expires=3600&X-Amz-SignedHeaders=host&X-Amz-Signature=858acb62fc2f8f8eca4ef7de37e318912fa1d7454c5d51d696b8af02a1eaf59b"
	botoPut = "http://clinic.local:27104/patient-bucket/PATIENT/abc-123?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=TESTKEY%2F20261201%2Fap-south-1%2Fs3%2Faws4_request&X-Amz-Date=20261201T164631Z&X-Amz-Expires=3600&X-Amz-SignedHeaders=content-type%3Bhost&X-Amz-Signature=0ca06dd465526be8abe5dc920831b05b094f53e7fc0aad296e57893431f56bb4"
)

func TestVerifyPresigned(t *testing.T) {
	signedAt := time.Date(2026, 12, 1, 16, 46, 31, 0, time.UTC)
	req := func(method, url, contentType string) *http.Request {
		r := httptest.NewRequest(method, url, nil)
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		return r
	}
	cases := []struct {
		name   string
		r      *http.Request
		secret string
		now    time.Time
		ok     bool
	}{
		{"download", req("GET", botoGet, ""), "TESTSECRET", signedAt.Add(time.Minute), true},
		{"upload", req("PUT", botoPut, "image/png"), "TESTSECRET", signedAt.Add(time.Minute), true},
		{"upload with other type", req("PUT", botoPut, "text/html"), "TESTSECRET", signedAt.Add(time.Minute), false},
		{"other file", req("GET", strings.Replace(botoGet, "abc-123", "abc-124", 1), ""), "TESTSECRET", signedAt.Add(time.Minute), false},
		{"other method", req("DELETE", botoGet, ""), "TESTSECRET", signedAt.Add(time.Minute), false},
		{"wrong secret", req("GET", botoGet, ""), "OTHER", signedAt.Add(time.Minute), false},
		{"expired", req("GET", botoGet, ""), "TESTSECRET", signedAt.Add(61 * time.Minute), false},
		{"unsigned listing", req("GET", "http://clinic.local:27104/patient-bucket", ""), "TESTSECRET", signedAt, false},
	}
	for _, c := range cases {
		err := verifyPresigned(c.r, "TESTKEY", c.secret, c.now)
		if (err == nil) != c.ok {
			t.Errorf("%s: got error %v, want ok=%v", c.name, err, c.ok)
		}
	}
}

func TestGuardS3AllowsThisComputerOnly(t *testing.T) {
	l := &launcher{secrets: secrets{S3Key: "TESTKEY", S3Secret: "TESTSECRET"}}
	h := l.guardS3(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for addr, want := range map[string]int{"127.0.0.1:5000": 200, "192.168.1.20:5000": 403} {
		r := httptest.NewRequest("GET", "http://clinic.local:27104/patient-bucket", nil)
		r.RemoteAddr = addr
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s: got %d, want %d", addr, w.Code, want)
		}
	}
}

func TestNormalizeName(t *testing.T) {
	for in, want := range map[string]string{"Clinic": "clinic", "ward-3.local": "ward-3", "": ""} {
		if got, err := normalizeName(in); err != nil || got != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"my clinic", "-x", "a.b", "x_y"} {
		if _, err := normalizeName(bad); err == nil {
			t.Errorf("%q: accepted", bad)
		}
	}
}

func TestAnnounceAnswersLookups(t *testing.T) {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Skip("GitHub's runner VMs don't deliver multicast; run this test on a real machine")
	}
	server, err := announce("care-anywhere-test.local")
	if err != nil {
		t.Fatalf("announce: %v", err)
	}
	defer server.Close()

	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	client, err := mdns.NewServer(ipv4.NewPacketConn(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, ip, err := client.QueryAddr(ctx, "care-anywhere-test.local")
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	t.Logf("care-anywhere-test.local -> %s", ip)
}

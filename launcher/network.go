package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pion/mdns/v2"
	"golang.org/x/net/ipv4"
)

// startMDNS answers "<name>.local" lookups on the local network with this computer's address.
func (l *launcher) startMDNS(s *service) error {
	name := l.getSettings().NetworkName
	if name == "" {
		s.set(off, "CARE is reachable from this computer only. Set a network name below to share it.")
		return nil
	}
	if runtime.GOOS == "darwin" {
		// macOS's Local Network privacy blocks the app's own multicast replies, so the system's
		// mDNS service (mDNSResponder, through dns-sd) announces the name instead.
		ip, err := lanIP()
		if err != nil {
			return err
		}
		// ponytail: the address is read once; after the Mac changes network, restart CARE Anywhere.
		cmd := exec.Command("/usr/bin/dns-sd", "-P", "CARE "+name, "_http._tcp", "local",
			fmt.Sprint(l.publicPort()), name+".local", ip)
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("dns-sd: %w", err)
		}
		go cmd.Wait()
		s.stop = func() { cmd.Process.Kill() }
	} else {
		server, err := announce(name + ".local")
		if err != nil {
			return err
		}
		s.stop = func() { server.Close() }
	}
	s.set(running, "Other devices on this network can open CARE at "+l.careURL())
	return nil
}

// lanIP is this computer's address on the network its default route uses.
func lanIP() (string, error) {
	conn, err := net.Dial("udp4", "192.0.2.1:9") // no packet is sent
	if err != nil {
		return "", fmt.Errorf("no network connection: %w", err)
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).IP.String(), nil
}

// publicPort is the port other devices open CARE on.
func (l *launcher) publicPort() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sharedPort == 0 {
		return l.port
	}
	return l.sharedPort
}

// announce answers mDNS lookups for host (for example "clinic.local") until closed.
func announce(host string) (*mdns.Conn, error) {
	addr, err := net.ResolveUDPAddr("udp4", mdns.DefaultAddressIPv4)
	if err != nil {
		return nil, err
	}
	// ListenMulticastUDP shares port 5353 with the OS's own mDNS service.
	conn, err := net.ListenMulticastUDP("udp4", nil, addr)
	if err != nil {
		return nil, fmt.Errorf("listening for mDNS: %w", err)
	}
	server, err := mdns.NewServer(ipv4.NewPacketConn(conn), nil, mdns.WithLocalNames(host))
	if err != nil {
		conn.Close()
		return nil, err
	}
	return server, nil
}

// listenAddr is where CARE's web app and file storage listen: every network interface when a
// network name is set, this computer only otherwise.
func (l *launcher) listenAddr(port int) string {
	if l.getSettings().NetworkName != "" {
		return fmt.Sprintf(":%d", port)
	}
	return fmt.Sprintf("127.0.0.1:%d", port)
}

// guardS3 lets this computer's programs use file storage freely, but requires requests from
// other devices to carry a valid, unexpired presigned-URL signature, as made by CARE's API.
func (l *launcher) guardS3(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if ip := net.ParseIP(host); (ip != nil && ip.IsLoopback()) || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		if err := verifyPresigned(r, l.secrets.S3Key, l.secrets.S3Secret, time.Now()); err != nil {
			http.Error(w, "forbidden: "+err.Error(), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// verifyPresigned checks an AWS Signature Version 4 presigned (query string) request.
// https://docs.aws.amazon.com/AmazonS3/latest/API/sigv4-query-string-auth.html
func verifyPresigned(r *http.Request, accessKey, secret string, now time.Time) error {
	q := r.URL.Query()
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		return errors.New("not a presigned request")
	}
	cred := strings.Split(q.Get("X-Amz-Credential"), "/")
	if len(cred) != 5 || cred[0] != accessKey || cred[3] != "s3" || cred[4] != "aws4_request" {
		return errors.New("unknown credential")
	}
	signed, err := time.Parse("20060102T150405Z", q.Get("X-Amz-Date"))
	if err != nil || signed.Format("20060102") != cred[1] {
		return errors.New("bad date")
	}
	expires, err := strconv.Atoi(q.Get("X-Amz-Expires"))
	if err != nil || now.After(signed.Add(time.Duration(expires)*time.Second)) || signed.After(now.Add(15*time.Minute)) {
		return errors.New("expired")
	}

	var query []string
	for k, vs := range q {
		if k == "X-Amz-Signature" {
			continue
		}
		for _, v := range vs {
			query = append(query, awsEncode(k, true)+"="+awsEncode(v, true))
		}
	}
	sort.Strings(query)

	signedHeaders := q.Get("X-Amz-SignedHeaders")
	var headers strings.Builder
	for _, h := range strings.Split(signedHeaders, ";") {
		v := r.Header.Get(h)
		if h == "host" {
			v = r.Host
		}
		headers.WriteString(h + ":" + strings.Join(strings.Fields(v), " ") + "\n")
	}

	canonical := strings.Join([]string{
		r.Method, awsEncode(r.URL.Path, false), strings.Join(query, "&"),
		headers.String(), signedHeaders, "UNSIGNED-PAYLOAD",
	}, "\n")
	scope := strings.Join(cred[1:], "/")
	digest := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + q.Get("X-Amz-Date") + "\n" + scope + "\n" + hex.EncodeToString(digest[:])

	key := []byte("AWS4" + secret)
	for _, part := range cred[1:] {
		key = hmacSHA256(key, part)
	}
	want := hex.EncodeToString(hmacSHA256(key, toSign))
	if !hmac.Equal([]byte(want), []byte(q.Get("X-Amz-Signature"))) {
		return errors.New("signature does not match")
	}
	return nil
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// awsEncode percent-encodes everything except A-Z a-z 0-9 - _ . ~ (and "/" in paths).
func awsEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' ||
			c == '-' || c == '_' || c == '.' || c == '~' || (c == '/' && !encodeSlash) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// careURL is the address to open CARE at: the network name when set.
func (l *launcher) careURL() string {
	if name := l.getSettings().NetworkName; name != "" {
		if p := l.publicPort(); p != 80 {
			return fmt.Sprintf("http://%s.local:%d", name, p)
		}
		return fmt.Sprintf("http://%s.local", name)
	}
	return fmt.Sprintf("http://127.0.0.1:%d", l.port)
}

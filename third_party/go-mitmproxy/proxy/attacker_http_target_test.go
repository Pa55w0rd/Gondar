package proxy

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lqqyt2423/go-mitmproxy/cert"
)

type targetEvidence struct {
	BaseAddon
	mu   sync.Mutex
	rows []string
}

func (a *targetEvidence) Response(f *Flow) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rows = append(a.rows, f.Request.URL.Host+"="+string(f.Response.Body))
}

func TestGondarPlainHTTPKeepAliveRoutesEachTarget(t *testing.T) {
	var mu sync.Mutex
	var visits []string
	origin := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			visits = append(visits, name+"="+r.Header.Get("Authorization")+";"+r.Header.Get("Cookie"))
			mu.Unlock()
			_, _ = io.WriteString(w, name)
		}))
	}
	a := origin("a")
	defer a.Close()
	b := origin("b")
	defer b.Close()
	p, err := NewProxy(&Options{NewCaFunc: cert.NewSelfSignCAMemory})
	if err != nil {
		t.Fatal(err)
	}
	// Ignore the host's proxy settings: every request in this test is loopback.
	p.SetUpstreamProxy(func(*http.Request) (*url.URL, error) { return nil, nil })
	defer p.attacker.client.CloseIdleConnections()
	evidence := &targetEvidence{}
	p.AddAddon(evidence)
	proxyServer := httptest.NewUnstartedServer(p.entry)
	proxyServer.Config.ConnContext = p.entry.server.ConnContext
	proxyServer.Listener = &wrapListener{Listener: proxyServer.Listener, proxy: p}
	proxyServer.Start()
	defer proxyServer.Close()
	conn, err := net.Dial("tcp", proxyServer.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	var wantVisits, wantEvidence []string
	for i, target := range []struct{ endpoint, name string }{
		{a.URL, "a"}, {a.URL, "a"}, {b.URL, "b"}, {a.URL, "a"}, {b.URL, "b"},
	} {
		req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/step/%d", target.endpoint, i), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer fixture-"+target.name)
		req.Header.Set("Cookie", "fixture="+target.name)
		wantVisits = append(wantVisits, target.name+"=Bearer fixture-"+target.name+";fixture="+target.name)
		wantEvidence = append(wantEvidence, req.URL.Host+"="+target.name)
		if err := req.WriteProxy(conn); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(reader, req)
		if err != nil {
			t.Error(err)
			break
		}
		body, readErr := io.ReadAll(resp.Body)
		closeErr := resp.Body.Close()
		if readErr != nil || closeErr != nil {
			t.Fatalf("read response: %v, close: %v", readErr, closeErr)
		}
		if resp.StatusCode != http.StatusOK || string(body) != target.name {
			t.Errorf("request %d to %s: status=%d body=%q, want target %q", i, req.URL.Host, resp.StatusCode, body, target.name)
			break
		}
	}
	mu.Lock()
	gotVisits := strings.Join(visits, "\n")
	mu.Unlock()
	if gotVisits != strings.Join(wantVisits, "\n") {
		t.Errorf("target credential routing:\ngot:\n%s\nwant:\n%s", gotVisits, strings.Join(wantVisits, "\n"))
	}
	evidence.mu.Lock()
	gotEvidence := strings.Join(evidence.rows, "\n")
	evidence.mu.Unlock()
	if gotEvidence != strings.Join(wantEvidence, "\n") {
		t.Errorf("recorded URL/response pairs:\ngot:\n%s\nwant:\n%s", gotEvidence, strings.Join(wantEvidence, "\n"))
	}
}

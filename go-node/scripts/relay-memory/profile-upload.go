//go:build ignore

// Run with profile-base.go or profile-candidate.go inside the matching module.
package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"time"
)

// An unknown-length body. Read sees the scratch space held while waiting
// for the next upload byte. Keep the actual transfer to a single byte.
type upload chan int

func (u upload) Read(p []byte) (int, error) {
	u <- len(p)
	p[0] = 1
	return 1, io.EOF
}

func probe(maxFrame int) {
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			n, err := io.Copy(io.Discard, r.Body)
			if err != nil || n != 1 || r.ContentLength != -1 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		w.Header().Set("Peer", r.RemoteAddr)
		w.WriteHeader(http.StatusNoContent)
	}))
	s.EnableHTTP2 = true
	s.Config.HTTP2 = &http.HTTP2Config{MaxReadFrameSize: maxFrame}
	s.StartTLS()
	defer s.Close()

	tlsConfig := s.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	tlsConfig.NextProtos = []string{"h2"}
	rt, want := transport(tlsConfig, maxFrame)
	c := http.Client{Transport: rt, Timeout: 5 * time.Second}
	defer c.CloseIdleConnections()
	check := func(r *http.Response, err error) string {
		if err != nil {
			log.Fatal(err)
		}
		r.Body.Close()
		if r.ProtoMajor != 2 || r.StatusCode != http.StatusNoContent {
			log.Fatalf("unexpected response: %s %s", r.Proto, r.Status)
		}
		return r.Header.Get("Peer")
	}
	// Wait for SETTINGS and require reuse of this connection.
	peer := check(c.Get(s.URL))
	u := make(upload, 1)
	if check(c.Post(s.URL, "application/octet-stream", u)) != peer {
		log.Fatal("HTTP/2 connection changed")
	}
	got := <-u
	fmt.Printf("%T peer_max_frame=%d upload_read_bytes=%d\n", rt, maxFrame, got)
	if got != want {
		log.Fatalf("expected %d bytes", want)
	}
}

func main() {
	probe(16 << 10)
	probe(1 << 20)
}

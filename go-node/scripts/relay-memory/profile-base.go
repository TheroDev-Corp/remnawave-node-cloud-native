//go:build ignore

package main

import (
	"crypto/tls"
	"net/http"

	"golang.org/x/net/http2"
)

func transport(cfg *tls.Config, maxFrame int) (http.RoundTripper, int) {
	return &http2.Transport{TLSClientConfig: cfg}, min(512<<10, maxFrame)
}

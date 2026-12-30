//go:build ignore

package main

import (
	"crypto/tls"
	"net/http"

	"github.com/xtls/xray-core/common/http2"
)

func transport(cfg *tls.Config, _ int) (http.RoundTripper, int) {
	return &http2.Transport{TLSClientConfig: cfg, Browser: http2.Chromium}, (16 << 10) - 9
}

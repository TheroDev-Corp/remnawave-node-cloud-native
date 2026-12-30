package parity

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestParityResponseVersions(t *testing.T) {
	const health = "/node/xray/healthcheck"
	const start = "/node/xray/start"
	oldHealth := map[string]any{"nodeVersion": "3.4.5-HA", "xrayVersion": "26.10.21", "isAlive": true}
	newHealth := map[string]any{"nodeVersion": "3.6.0-HA", "xrayVersion": "26.12.22", "isAlive": true}
	oldStart := map[string]any{"version": "26.10.21", "nodeInformation": map[string]any{"version": "3.4.5-HA"}}
	newStart := map[string]any{"version": "26.12.22", "nodeInformation": map[string]any{"version": "3.6.0-HA"}}
	version := map[string]any{"version": "26.12.22"}
	for _, tt := range []struct {
		name, path string
		a, b       map[string]any
		match      bool
	}{
		{"health", health, oldHealth, newHealth, true},
		{"health alias", "/Node/Xray/Healthcheck/", oldHealth, newHealth, true},
		{"start", start, oldStart, newStart, true},
		{"other route", "/node/plugin/sync", oldStart, newStart, false},
		{"unrelated version", health, version, map[string]any{"version": "other"}, false},
		{"missing key", start, version, map[string]any{}, false},
		{"null", start, version, map[string]any{"version": nil}, false},
		{"wrong type", start, version, map[string]any{"version": json.Number("26")}, false},
		{"blank", start, version, map[string]any{"version": " "}, false},
		{"health status", health, oldHealth, map[string]any{"nodeVersion": "3.6.0-HA", "xrayVersion": "26.12.22", "isAlive": false}, false},
		{"sibling field", start, oldStart, map[string]any{"version": "26.12.22", "nodeInformation": map[string]any{"version": "3.6.0-HA", "extra": true}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := normalizeResponse(tt.path, map[string]any{"response": tt.a})
			b := normalizeResponse(tt.path, map[string]any{"response": tt.b})
			if reflect.DeepEqual(a, b) != tt.match {
				t.Fatalf("want match=%v, got %v and %v", tt.match, a, b)
			}
		})
	}
	if oldHealth["nodeVersion"] != "3.4.5-HA" || oldStart["nodeInformation"].(map[string]any)["version"] != "3.4.5-HA" {
		t.Fatal("normalization modified the original response")
	}
}

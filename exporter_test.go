package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

const psJSON = `{"models":[
 {"name":"qwen3:8b","size":6000,"size_vram":5000,"context_length":4096,
  "expires_at":"2026-12-08T12:05:00Z",
  "details":{"format":"gguf","family":"qwen3","parameter_size":"8B","quantization_level":"Q4_K_M"}},
 {"name":"forever:latest","size":1,"size_vram":1,"expires_at":"2318-01-01T00:00:00Z"}]}`

func TestOllamaCollector(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(psJSON)) }))
	defer srv.Close()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	c := &ollamaCollector{url: srv.URL, client: srv.Client(), now: func() time.Time { return now }}

	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(c)
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	vals := map[string]map[string]float64{}
	for _, mf := range mfs {
		vals[mf.GetName()] = map[string]float64{}
		for _, m := range mf.Metric {
			model := ""
			for _, l := range m.Label {
				if l.GetName() == "model" {
					model = l.GetValue()
				}
			}
			vals[mf.GetName()][model] = m.Gauge.GetValue()
		}
	}
	if vals["ollama_up"][""] != 1 {
		t.Error("ollama_up != 1")
	}
	if vals["ollama_model_memory_bytes"]["qwen3:8b"] != 6000 {
		t.Error("memory")
	}
	if vals["ollama_model_expires_in_seconds"]["qwen3:8b"] != 300 {
		t.Errorf("expires: %v", vals["ollama_model_expires_in_seconds"])
	}
	if _, ok := vals["ollama_model_expires_in_seconds"]["forever:latest"]; ok {
		t.Error("forever model must have no expiry metric")
	}
}

func TestOllamaDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "x", 500) }))
	defer srv.Close()
	c := &ollamaCollector{url: srv.URL, client: srv.Client(), now: time.Now}
	n, err := testutil.GatherAndCount(func() *prometheus.Registry { r := prometheus.NewRegistry(); r.MustRegister(c); return r }(), "ollama_up", "ollama_model_memory_bytes")
	if err != nil || n != 1 {
		t.Fatalf("want only ollama_up, got %d, %v", n, err)
	}
}

func TestBlobNamesAndPick(t *testing.T) {
	dir := t.TempDir()
	sha := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tmpl := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	mf := `{"layers":[{"mediaType":"application/vnd.ollama.image.model","digest":"sha256:` + sha + `"},
	 {"mediaType":"application/vnd.ollama.image.template","digest":"sha256:` + tmpl + `"}]}`
	for _, p := range []string{"registry.ollama.ai/library/qwen3/latest", "registry.ollama.ai/library/qwen3/8b", "hf.co/user/repo/Q4"} {
		f := filepath.Join(dir, "manifests", p)
		os.MkdirAll(filepath.Dir(f), 0o755)
		os.WriteFile(f, []byte(mf), 0o644)
	}
	idx := blobNames(dir)
	if len(idx[sha]) != 3 || len(idx[tmpl]) != 0 {
		t.Fatalf("index: %v", idx)
	}
	if got := pickNames(idx[sha], map[string]bool{"qwen3:8b": true}); got != "qwen3:8b" {
		t.Errorf("pick loaded: %q", got)
	}
	if got := pickNames(idx[sha], nil); got != "hf.co/user/repo:Q4,qwen3:8b,qwen3:latest" {
		t.Errorf("pick all: %q", got)
	}
	if got := pickNames(nil, nil); got != "unknown" {
		t.Errorf("unknown: %q", got)
	}
}

func TestFlagValue(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
		ok   bool
	}{
		{[]string{"x", "--model", "a"}, "a", true},
		{[]string{"x", "--model=b"}, "b", true},
		{[]string{"x", "--model"}, "", false},
		{[]string{"x"}, "", false},
	} {
		if got, ok := flagValue(tc.args, "--model"); got != tc.want || ok != tc.ok {
			t.Errorf("%v: %q %v", tc.args, got, ok)
		}
	}
}

func TestSumWeightsPrefersOneFormat(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "model.safetensors"), make([]byte, 100), 0o644)
	os.WriteFile(filepath.Join(dir, "pytorch_model.bin"), make([]byte, 100), 0o644)
	if n, ok := sumWeights(dir); !ok || n != 100 {
		t.Errorf("got %d %v", n, ok)
	}
}

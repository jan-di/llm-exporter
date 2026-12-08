package main

// mlx-audio collector, using only what is visible from outside the server:
//   - loaded models:     public GET /v1/models (OpenAI-compatible list)
//   - weights per model: size of the model files in the Hugging Face cache (or local dir)
//   - total memory:      phys_footprint/RSS of the server process (matched by command line)

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/shirou/gopsutil/v4/process"
)

var (
	descMAUp      = prometheus.NewDesc("mlx_audio_up", "1 if /v1/models answered", nil, nil)
	descMALoaded  = prometheus.NewDesc("mlx_audio_model_loaded", "Model is loaded in the server", []string{"model"}, nil)
	descMAWeights = prometheus.NewDesc("mlx_audio_model_weights_bytes", "Size of the model's weight files on disk (~ weights in memory)", []string{"model"}, nil)
	descMAProcess = prometheus.NewDesc("mlx_audio_process_memory_bytes", "Measured memory of the mlx-audio server process", []string{"pid"}, nil)
)

// Weight formats in order of preference. Repos often ship several formats of the
// same weights; only the first format present is counted.
var weightExts = []string{".safetensors", ".npz", ".gguf", ".bin", ".pt", ".pth"}

type mlxAudioCollector struct {
	url     string // e.g. http://127.0.0.1:8000
	match   string // substring of the server's command line
	hfCache string // Hugging Face hub cache dir
	client  *http.Client

	mu     sync.Mutex
	sizes  map[string]cachedSize // weights size by resolved directory
	warned map[string]bool       // models we already logged a "weights not found" for
}

type cachedSize struct {
	mtime time.Time
	size  uint64
	found bool
}

func newMLXAudioCollector(url, match, hfCache string, client *http.Client) *mlxAudioCollector {
	return &mlxAudioCollector{url: url, match: match, hfCache: hfCache, client: client, sizes: map[string]cachedSize{}, warned: map[string]bool{}}
}

func (c *mlxAudioCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- descMAUp
	ch <- descMALoaded
	ch <- descMAWeights
	ch <- descMAProcess
}

func (c *mlxAudioCollector) Collect(ch chan<- prometheus.Metric) {
	up := 0.0
	if models, err := c.models(); err == nil {
		up = 1
		for _, m := range models {
			ch <- prometheus.MustNewConstMetric(descMALoaded, prometheus.GaugeValue, 1, m)
			if size, ok := c.weightsSize(m); ok {
				ch <- prometheus.MustNewConstMetric(descMAWeights, prometheus.GaugeValue, float64(size), m)
			} else {
				c.warnOnce(m)
			}
		}
	} else {
		log.Printf("mlx-audio /v1/models: %v", err)
	}
	ch <- prometheus.MustNewConstMetric(descMAUp, prometheus.GaugeValue, up)

	procs, _ := process.Processes()
	self := int32(os.Getpid())
	for _, p := range procs {
		cmd, err := p.Cmdline()
		if err != nil || !strings.Contains(cmd, c.match) || p.Pid == self {
			continue
		}
		if mem, err := processMemory(p); err == nil {
			ch <- prometheus.MustNewConstMetric(descMAProcess, prometheus.GaugeValue, float64(mem), strconv.Itoa(int(p.Pid)))
		}
	}
}

func (c *mlxAudioCollector) models() ([]string, error) {
	resp, err := c.client.Get(c.url + "/v1/models")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(body.Data))
	for _, d := range body.Data {
		out = append(out, d.ID)
	}
	return out, nil
}

// weightsSize returns the size of a model's weight files: a local directory, or
// the snapshot of an HF repo id in the hub cache (models--<org>--<name>/snapshots/<rev>).
// Results are cached until the directory's mtime changes.
func (c *mlxAudioCollector) weightsSize(model string) (uint64, bool) {
	dir := c.modelDir(model)
	if dir == "" {
		return 0, false
	}
	st, err := os.Stat(dir)
	if err != nil {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.sizes[dir]; ok && e.mtime.Equal(st.ModTime()) {
		return e.size, e.found
	}
	size, found := sumWeights(dir)
	c.sizes[dir] = cachedSize{st.ModTime(), size, found}
	return size, found
}

func (c *mlxAudioCollector) warnOnce(model string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.warned[model] {
		c.warned[model] = true
		log.Printf("mlx-audio: no weight files found for model %q (looked in %q and as a local dir); check -mlx-audio-hf-cache", model, c.hfCache)
	}
}

func (c *mlxAudioCollector) modelDir(model string) string {
	if st, err := os.Stat(model); err == nil && st.IsDir() {
		return model
	}
	repo := filepath.Join(c.hfCache, "models--"+strings.ReplaceAll(model, "/", "--"))
	if ref, err := os.ReadFile(filepath.Join(repo, "refs", "main")); err == nil {
		return filepath.Join(repo, "snapshots", strings.TrimSpace(string(ref)))
	}
	if snaps, _ := filepath.Glob(filepath.Join(repo, "snapshots", "*")); len(snaps) > 0 {
		return snaps[len(snaps)-1]
	}
	return ""
}

func sumWeights(dir string) (uint64, bool) {
	byExt := map[string]uint64{}
	filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		ext := filepath.Ext(path)
		for _, w := range weightExts {
			if ext == w {
				if st, err := os.Stat(path); err == nil { // follows the snapshot symlink to the blob
					byExt[ext] += uint64(st.Size())
				}
				break
			}
		}
		return nil
	})
	for _, ext := range weightExts {
		if byExt[ext] > 0 {
			return byExt[ext], true
		}
	}
	return 0, false
}

func defaultHFCache() string {
	if v := os.Getenv("HF_HUB_CACHE"); v != "" {
		return v
	}
	if v := os.Getenv("HF_HOME"); v != "" {
		return filepath.Join(v, "hub")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "huggingface", "hub")
}

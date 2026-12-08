package main

// Ollama collector.
//
//   - loaded models, memory, expiry: GET /api/ps
//   - measured memory per runner:    child processes of `ollama serve` that have a --model argument
//
// The model of a runner is either a model name (MLX, used as is) or a blob path
// (GGUF, mapped to names via the manifests in the models dir).

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/shirou/gopsutil/v4/process"
)

var (
	blobRE = regexp.MustCompile(`sha256[-:]([0-9a-f]{64})`)

	// Layer types that are shared between models and say nothing about the weights.
	sharedLayers = []string{"template", "license", "params", "system", "messages"}

	// Ollama's "keep forever" is an expires_at far in the future; treat anything
	// further away than this as "no expiry".
	maxExpiry = 365 * 24 * time.Hour

	descOllamaUp      = prometheus.NewDesc("ollama_up", "1 if /api/ps answered", nil, nil)
	descOllamaModel   = prometheus.NewDesc("ollama_model_memory_bytes", "Memory per loaded model from /api/ps (MLX: measured by the runner, GGUF: Ollama's estimate)", []string{"model"}, nil)
	descOllamaVRAM    = prometheus.NewDesc("ollama_model_vram_bytes", "Part of the model's memory that is on the GPU, from /api/ps", []string{"model"}, nil)
	descOllamaCtx     = prometheus.NewDesc("ollama_model_context_length", "Context length the model is loaded with", []string{"model"}, nil)
	descOllamaExpires = prometheus.NewDesc("ollama_model_expires_in_seconds", "Seconds until the model is unloaded (absent when kept loaded forever)", []string{"model"}, nil)
	descOllamaInfo    = prometheus.NewDesc("ollama_model_info", "Details of a loaded model (always 1)", []string{"model", "family", "parameter_size", "quantization", "format"}, nil)
	descOllamaRunner  = prometheus.NewDesc("ollama_runner_memory_bytes", "Measured memory of the runner process (macOS: phys_footprint, else RSS)", []string{"model", "runner", "pid"}, nil)
)

type ollamaCollector struct {
	url       string
	modelsDir string
	client    *http.Client
	now       func() time.Time // for tests
}

func (c *ollamaCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{descOllamaUp, descOllamaModel, descOllamaVRAM, descOllamaCtx,
		descOllamaExpires, descOllamaInfo, descOllamaRunner} {
		ch <- d
	}
}

func (c *ollamaCollector) Collect(ch chan<- prometheus.Metric) {
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}

	loaded := map[string]bool{}
	models, err := c.apiPS()
	if err != nil {
		log.Printf("ollama /api/ps: %v", err)
	}
	for _, m := range models {
		loaded[m.Name] = true
		gauge(descOllamaModel, float64(m.Size), m.Name)
		gauge(descOllamaVRAM, float64(m.SizeVRAM), m.Name)
		gauge(descOllamaCtx, float64(m.ContextLength), m.Name)
		gauge(descOllamaInfo, 1, m.Name, m.Details.Family, m.Details.ParameterSize, m.Details.QuantizationLevel, m.Details.Format)
		if left, ok := c.expiresIn(m.ExpiresAt); ok {
			gauge(descOllamaExpires, left.Seconds(), m.Name)
		}
	}
	up := 1.0
	if err != nil {
		up = 0
	}
	gauge(descOllamaUp, up)

	var index map[string][]string // loaded lazily, only if a blob path shows up
	for _, r := range ollamaRunners() {
		model := r.model
		if m := blobRE.FindStringSubmatch(model); m != nil {
			if index == nil {
				index = blobNames(c.modelsDir)
			}
			model = pickNames(index[m[1]], loaded)
		}
		mem, err := processMemory(r.proc)
		if err != nil {
			continue // process gone or not readable by this user
		}
		gauge(descOllamaRunner, float64(mem), model, r.binary, strconv.Itoa(int(r.proc.Pid)))
	}
}

// expiresIn converts expires_at to a remaining duration. ok is false if the
// value is missing, unparsable or so far away that it means "forever".
func (c *ollamaCollector) expiresIn(expiresAt string) (time.Duration, bool) {
	t, err := time.Parse(time.RFC3339Nano, expiresAt)
	if err != nil || t.Year() <= 1 {
		return 0, false
	}
	left := t.Sub(c.now())
	if left > maxExpiry {
		return 0, false
	}
	return max(left, 0), true
}

type psModel struct {
	Name          string `json:"name"`
	Size          uint64 `json:"size"`
	SizeVRAM      uint64 `json:"size_vram"`
	ContextLength int    `json:"context_length"`
	ExpiresAt     string `json:"expires_at"`
	Details       struct {
		Format            string `json:"format"`
		Family            string `json:"family"`
		ParameterSize     string `json:"parameter_size"`
		QuantizationLevel string `json:"quantization_level"`
	} `json:"details"`
}

func (c *ollamaCollector) apiPS() ([]psModel, error) {
	resp, err := c.client.Get(c.url + "/api/ps")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	var body struct {
		Models []psModel `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	return body.Models, nil
}

// blobNames maps blob sha -> model names, from manifests/<host>/<namespace>/<model>/<tag>.
func blobNames(modelsDir string) map[string][]string {
	index := map[string][]string{}
	root := filepath.Join(modelsDir, "manifests")
	files, _ := filepath.Glob(filepath.Join(root, "*", "*", "*", "*"))
	for _, f := range files {
		rel, err := filepath.Rel(root, f)
		if err != nil {
			continue
		}
		p := strings.Split(rel, string(filepath.Separator))
		if len(p) != 4 {
			continue
		}
		name := p[2] + ":" + p[3]
		if p[0] != "registry.ollama.ai" || p[1] != "library" {
			name = p[0] + "/" + p[1] + "/" + name
		}
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var mf struct {
			Layers []struct {
				MediaType string `json:"mediaType"`
				Digest    string `json:"digest"`
			} `json:"layers"`
		}
		if json.Unmarshal(data, &mf) != nil {
			continue
		}
	layers:
		for _, l := range mf.Layers {
			for _, s := range sharedLayers {
				if strings.Contains(l.MediaType, s) {
					continue layers
				}
			}
			if m := blobRE.FindStringSubmatch(l.Digest); m != nil {
				index[m[1]] = append(index[m[1]], name)
			}
		}
	}
	return index
}

// pickNames prefers names reported as loaded (qwen3:latest and qwen3:8b share weights).
func pickNames(names []string, loaded map[string]bool) string {
	var hit []string
	for _, n := range names {
		if loaded[n] {
			hit = append(hit, n)
		}
	}
	if len(hit) == 0 {
		hit = names
	}
	if len(hit) == 0 {
		return "unknown"
	}
	sort.Strings(hit)
	return strings.Join(hit, ",")
}

type runner struct {
	proc   *process.Process
	model  string
	binary string
}

// ollamaRunners returns every descendant of `ollama serve` that has a --model argument.
func ollamaRunners() []runner {
	procs, err := process.Processes()
	if err != nil {
		return nil
	}
	var out []runner
	for _, srv := range procs {
		args, err := srv.CmdlineSlice()
		if err != nil || len(args) == 0 ||
			!strings.Contains(strings.ToLower(filepath.Base(args[0])), "ollama") || !contains(args, "serve") {
			continue
		}
		for _, child := range descendants(srv) {
			a, err := child.CmdlineSlice()
			if err != nil {
				continue
			}
			if model, ok := flagValue(a, "--model"); ok {
				out = append(out, runner{child, model, filepath.Base(a[0])})
			}
		}
	}
	return out
}

// flagValue returns the value of "--name value" or "--name=value".
func flagValue(args []string, name string) (string, bool) {
	for i, v := range args {
		if v == name && i+1 < len(args) {
			return args[i+1], true
		}
		if rest, ok := strings.CutPrefix(v, name+"="); ok {
			return rest, true
		}
	}
	return "", false
}

func descendants(p *process.Process) []*process.Process {
	children, _ := p.Children()
	var all []*process.Process
	for _, c := range children {
		all = append(all, c)
		all = append(all, descendants(c)...)
	}
	return all
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// llm-exporter: Prometheus exporter for local model servers (Ollama, mlx-audio).
//
// Reports which models are currently loaded, how much memory they take and, where
// the server tells us, how long they stay loaded. See README.md for the metrics.
//
// Run natively on the model host, as the same user as the servers (or root).
package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func main() {
	home, _ := os.UserHomeDir()
	defModels := os.Getenv("OLLAMA_MODELS")
	if defModels == "" {
		defModels = filepath.Join(home, ".ollama", "models")
	}
	listen := flag.String("listen", ":9877", "address for /metrics")
	enableOllama := flag.Bool("ollama", false, "enable the Ollama collector")
	ollamaURL := flag.String("ollama-url", "http://localhost:11434", "Ollama API base URL")
	modelsDir := flag.String("ollama-models-dir", defModels, "Ollama models directory (manifests/, blobs/)")
	enableMLXAudio := flag.Bool("mlx-audio", false, "enable the mlx-audio collector")
	mlxAudioURL := flag.String("mlx-audio-url", "http://127.0.0.1:8000", "mlx-audio server base URL")
	mlxAudioMatch := flag.String("mlx-audio-match", "mlx_audio.server", "substring of the mlx-audio server's command line")
	hfCache := flag.String("mlx-audio-hf-cache", defaultHFCache(), "Hugging Face hub cache dir (for mlx-audio model sizes)")
	flag.Parse()

	if !*enableOllama && !*enableMLXAudio {
		log.Fatal("no collector enabled: pass -ollama and/or -mlx-audio")
	}

	client := &http.Client{Timeout: 3 * time.Second}
	reg := prometheus.NewRegistry()
	if *enableOllama {
		reg.MustRegister(&ollamaCollector{
			url:       strings.TrimRight(*ollamaURL, "/"),
			modelsDir: *modelsDir,
			client:    client,
			now:       time.Now,
		})
	}
	if *enableMLXAudio {
		reg.MustRegister(newMLXAudioCollector(strings.TrimRight(*mlxAudioURL, "/"), *mlxAudioMatch, *hfCache, client))
	}

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<a href="/metrics">/metrics</a>`))
	})
	srv := &http.Server{
		Addr:              *listen,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second,
	}
	log.Printf("listening on %s", *listen)
	log.Fatal(srv.ListenAndServe())
}

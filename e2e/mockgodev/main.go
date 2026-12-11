//go:build e2e

// Command mockgodev stands in for go.dev and dl.google.com in the end-to-end test of go-up (the
// e2e package). It serves, over HTTPS, the release feed and the files that its configuration
// lists, as go.dev does: /dl/<file> on go.dev redirects to /go/<file> on dl.google.com. It reads
// the configuration again for every request, so that the test can change what it serves between
// two runs of go-up.
package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// config is what the test writes to the file given with -config.
type config struct {
	// Feed is the release feed, served as it is for /dl/?mode=json, with or without
	// include=all.
	Feed jsontext.Value `json:"feed"`
	// Files are the files that dl.google.com serves, by name.
	Files map[string]file `json:"files"`
}

// file is a file that dl.google.com serves.
type file struct {
	// Path is where the file is in this container.
	Path string `json:"path"`
	// Stall stops the transfer after stallBytes, without closing the connection, until the
	// client ends it.
	Stall bool `json:"stall"`
}

// stallBytes is how much of a stalled file is sent: enough for the client to be in the middle
// of the download.
const stallBytes = 1 << 20

func main() {
	addr := flag.String("addr", ":443", "address to listen on")
	configPath := flag.String("config", "", "configuration file (JSON)")
	cert := flag.String("cert", "", "certificate of go.dev and dl.google.com (PEM)")
	key := flag.String("key", "", "key of the certificate (PEM)")
	flag.Parse()
	log.SetFlags(log.Lmicroseconds)

	srv := &http.Server{
		Addr:              *addr,
		Handler:           handler{configPath: *configPath},
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Fatal(srv.ListenAndServeTLS(*cert, *key))
}

// handler serves the requests for both hosts.
type handler struct {
	configPath string
}

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	log.Printf("%s https://%s%s", r.Method, host, r.URL.RequestURI())

	data, err := os.ReadFile(h.configPath)
	if err != nil {
		log.Print(err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var cfg config
	if err := json.Unmarshal(data, &cfg); err != nil {
		log.Print(err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	switch {
	case host == "go.dev" && r.URL.Path == "/dl/" && r.URL.Query().Get("mode") == "json":
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(cfg.Feed)
	case host == "go.dev" && strings.HasPrefix(r.URL.Path, "/dl/"):
		http.Redirect(w, r, "https://dl.google.com/go/"+strings.TrimPrefix(r.URL.Path, "/dl/"), http.StatusFound)
	case host == "dl.google.com" && strings.HasPrefix(r.URL.Path, "/go/"):
		serveFile(w, r, cfg.Files[strings.TrimPrefix(r.URL.Path, "/go/")])
	default:
		http.NotFound(w, r)
	}
}

// serveFile sends f, or 404 when the configuration does not list it.
func serveFile(w http.ResponseWriter, r *http.Request, f file) {
	if f.Path == "" {
		http.NotFound(w, r)
		return
	}
	fh, err := os.Open(f.Path)
	if err != nil {
		log.Print(err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() { _ = fh.Close() }()
	info, err := fh.Stat()
	if err != nil {
		log.Print(err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !f.Stall {
		http.ServeContent(w, r, "", info.ModTime(), fh)
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	if _, err := io.CopyN(w, fh, stallBytes); err != nil {
		log.Print(err)
		return
	}
	if err := http.NewResponseController(w).Flush(); err != nil {
		log.Print(err)
		return
	}
	log.Printf("stalled %s after %d bytes", f.Path, stallBytes)
	<-r.Context().Done()
	log.Printf("client left %s", f.Path)
}

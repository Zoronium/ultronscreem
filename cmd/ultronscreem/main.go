// Command ultronscreem is a reverse proxy that traps scanners.
//
//	UPSTREAM_URL=http://localhost:3000 ultronscreem
//	ultronscreem report < trap.log
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Zoronium/ultronscreem"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "report" {
		if err := ultronscreem.Report(os.Stdin, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	upstream, err := url.Parse(os.Getenv("UPSTREAM_URL"))
	if err != nil || upstream.Host == "" {
		log.Fatal("set UPSTREAM_URL, e.g. http://localhost:3000")
	}
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	trust := os.Getenv("TRUST_PROXY") == "true"
	var decoys []string
	for _, d := range strings.Split(os.Getenv("DECOYS"), ",") {
		if d = strings.TrimRight(strings.TrimSpace(d), "/"); d == "" {
			continue
		}
		if !strings.HasPrefix(d, "/") {
			log.Fatalf("DECOYS: %q must start with /", d)
		}
		decoys = append(decoys, d)
	}

	proxy := &httputil.ReverseProxy{
		FlushInterval: -1, // do not hold back streamed responses
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(upstream)
			p.Out.Host = p.In.Host
			if trust {
				p.Out.Header["X-Forwarded-For"] = p.In.Header["X-Forwarded-For"]
			}
			p.SetXForwarded()
			if proto := p.In.Header.Get("X-Forwarded-Proto"); trust && proto != "" {
				p.Out.Header.Set("X-Forwarded-Proto", proto)
			}
		},
	}
	rec := ultronscreem.NewRecorder(os.Stdout)
	srv := &http.Server{
		Addr:              addr,
		Handler:           ultronscreem.New(proxy, ultronscreem.Config{Decoys: decoys, TrustProxy: trust, Recorder: rec}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		log.Printf("listening on %s, forwarding to %s", addr, upstream.Redacted())
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	<-ctx.Done()
	wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.Shutdown(wait)
	rec.Close()
}

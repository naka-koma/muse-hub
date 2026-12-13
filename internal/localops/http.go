package localops

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nakakoma/muse-hub/internal/asyncjobs"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const address = "127.0.0.1:18787"
const domain = "muse-hub-ops.localhost"

func credentials(server bool) (*tls.Config, error) {
	root, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, "MuseHubOps")
	role, peer := "dot", "hub"
	if server {
		role, peer = peer, role
	}
	key, err := tls.LoadX509KeyPair(filepath.Join(dir, role+".crt"), filepath.Join(dir, role+".key"))
	if err != nil {
		return nil, err
	}
	pem, err := os.ReadFile(filepath.Join(dir, peer+"-ca.crt"))
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("invalid peer CA")
	}
	config := &tls.Config{Certificates: []tls.Certificate{key}, MinVersion: tls.VersionTLS13}
	if server {
		config.ClientAuth = tls.RequireAndVerifyClientCert
		config.ClientCAs = roots
	} else {
		config.RootCAs = roots
		config.ServerName = domain
	}
	return config, nil
}
func valid(op string) bool { return op == "status" || op == "preview" || op == "request" }
func (c controller) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	op := strings.TrimPrefix(r.URL.Path, "/")
	if r.Method != "POST" || !valid(op) || r.URL.RawQuery != "" || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(c.operate(r.Context(), op))
}

// Start has no executor parameter. Production requests can only dry-run.
func Start(jobs *asyncjobs.Manager) (func(), error) {
	cfg, err := credentials(true)
	if err != nil {
		return nil, err
	}
	listener, err := tls.Listen("tcp4", address, cfg)
	if err != nil {
		return nil, err
	}
	server := &http.Server{Handler: controller{jobs: jobs}, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 4096}
	go server.Serve(listener)
	return func() { _ = server.Close() }, nil
}
func Command(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 1 || !valid(args[0]) {
		return errors.New("usage: muse-hub ops status|preview|request")
	}
	cfg, err := credentials(false)
	if err != nil {
		return errors.New("local operator credentials unavailable")
	}
	return call(ctx, args[0], address, cfg, out)
}
func call(ctx context.Context, op, addr string, cfg *tls.Config, out io.Writer) error {
	transport := &http.Transport{TLSClientConfig: cfg, DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, "POST", "https://"+addr+"/"+op, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("local operator endpoint unavailable or identity rejected")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("local operator endpoint returned %d", resp.StatusCode)
	}
	var state result
	if err = json.NewDecoder(io.LimitReader(resp.Body, 1024)).Decode(&state); err != nil {
		return err
	}
	if err = json.NewEncoder(out).Encode(state); err != nil {
		return err
	}
	if op == "request" && state.Decision != "updated" {
		return errors.New("update not applied")
	}
	return nil
}

package qq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"
)

const (
	DefaultWebhookAddr = "0.0.0.0:8080"
	DefaultWebhookPath = "/qq/webhook"
)

// WebhookHandler returns an http.Handler implementing QQ Official Bot Webhook v2:
// - OpCode 13 Callback URL Validation (Ed25519 signature over event_ts + plain_token)
// - X-Signature-Ed25519 / X-Signature-Timestamp verification for incoming dispatches
// - Immediate OpCode 12 HTTP Callback ACK + async dispatch for C2C & Group events
func (c *Channel) WebhookHandler() http.Handler {
	return http.HandlerFunc(c.handleWebhookHTTP)
}

func (c *Channel) startWebhookServer(ctx context.Context) error {
	cfg := c.cfgMgr.Get().Channels.QQ
	addr := strings.TrimSpace(cfg.WebhookAddr)
	if addr == "" {
		addr = DefaultWebhookAddr
	}
	path := strings.TrimSpace(cfg.WebhookPath)
	if path == "" {
		path = DefaultWebhookPath
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	mux := http.NewServeMux()
	mux.Handle(path, c.WebhookHandler())

	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		c.setStatus("error", fmt.Sprintf("listen webhook %s: %v", addr, err))
		return fmt.Errorf("qq webhook listen %s: %w", addr, err)
	}

	c.mu.Lock()
	c.webhookSrv = srv
	c.mu.Unlock()
	c.setStatus("online", "")

	tlsCert := strings.TrimSpace(cfg.WebhookTLSCert)
	tlsKey := strings.TrimSpace(cfg.WebhookTLSKey)
	if tlsCert != "" && tlsKey != "" {
		log.Printf("[qq] webhook listening on https://%s%s", ln.Addr().String(), path)
	} else {
		log.Printf("[qq] webhook listening on http://%s%s", ln.Addr().String(), path)
	}

	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		var serveErr error
		if tlsCert != "" && tlsKey != "" {
			serveErr = srv.ServeTLS(ln, tlsCert, tlsKey)
		} else {
			serveErr = srv.Serve(ln)
		}
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			log.Printf("[qq] webhook server error: %v", serveErr)
			c.setStatus("error", serveErr.Error())
		}
	}()

	// Shutdown server cleanly when runCtx cancels
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shCtx)
	}()

	return nil
}

func (c *Channel) handleWebhookHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil {
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}

	var payload Payload
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		http.Error(w, "invalid json payload", http.StatusBadRequest)
		return
	}

	cfg := c.cfgMgr.Get().Channels.QQ
	secret := strings.TrimSpace(cfg.ClientSecret)

	// OpCode 13: QQ Open Platform Webhook URL Validation
	if payload.Op == OpCallbackValidation {
		var req ValidationRequest
		if err := json.Unmarshal(payload.D, &req); err != nil {
			http.Error(w, "invalid validation payload", http.StatusBadRequest)
			return
		}
		sig, err := SignCallbackValidation(secret, req.EventTS, req.PlainToken)
		if err != nil {
			http.Error(w, "failed to sign validation challenge", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(ValidationResponse{
			PlainToken: req.PlainToken,
			Signature:  sig,
		})
		return
	}

	// Verify Ed25519 signature for all callback events (enabled by default)
	verifySig := true
	if cfg.VerifySignature != nil {
		verifySig = *cfg.VerifySignature
	}
	if verifySig {
		ts := r.Header.Get("X-Signature-Timestamp")
		sig := r.Header.Get("X-Signature-Ed25519")
		if !VerifyWebhookSignature(secret, ts, sig, rawBody) {
			log.Printf("[qq] webhook rejected: invalid Ed25519 signature (ts=%q)", ts)
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
	}

	if payload.Op == OpDispatch {
		dispatchCtx := c.dispatchContext()
		go c.handleDispatchEvent(dispatchCtx, payload)
	}

	// Reply immediately with HTTP 200 + OpCode 12 HTTP Callback ACK
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"op":12,"d":0}`))
}

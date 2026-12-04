package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"yuancheng/v1/signaling-server/internal/auth"
	"yuancheng/v1/signaling-server/internal/signaling"
	"yuancheng/v1/signaling-server/internal/store"
	"yuancheng/v1/signaling-server/internal/stun"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	httpAddr := flag.String("http", envOr("HTTP_ADDR", ":8443"), "HTTP/WebSocket signaling listen address")
	stunAddr := flag.String("stun", envOr("STUN_ADDR", ":3478"), "UDP STUN listen address")
	stunPublic := flag.String("stun-public", envOr("STUN_PUBLIC", "stun:127.0.0.1:3478"), "Public STUN URL advertised to clients")
	dbPath := flag.String("db", envOr("DB_PATH", "./data/yuancheng_v1.db"), "SQLite database path")
	ownerUser := flag.String("owner-user", envOr("OWNER_USER", ""), "Optional initial username to seed")
	ownerPass := flag.String("owner-pass", envOr("OWNER_PASS", ""), "Optional initial password to seed")
	tokenSecret := flag.String("token-secret", envOr("TOKEN_SECRET", ""), "HMAC token signing secret")
	tlsCert := flag.String("tls-cert", envOr("TLS_CERT", ""), "Optional TLS certificate PEM file")
	tlsKey := flag.String("tls-key", envOr("TLS_KEY", ""), "Optional TLS private key PEM file")
	flag.Parse()

	st, err := store.Open(*dbPath)
	if err != nil {
		log.Fatalf("open sqlite store: %v", err)
	}
	defer st.Close()

	authSvc := auth.NewService(st, *tokenSecret)
	if *ownerUser != "" && *ownerPass != "" {
		if err := authSvc.EnsureOwner(*ownerUser, *ownerPass); err != nil {
			log.Fatalf("ensure owner account: %v", err)
		}
	}

	stunSrv := stun.NewServer(*stunAddr)
	if err := stunSrv.Start(); err != nil {
		log.Fatalf("start stun server: %v", err)
	}
	defer stunSrv.Close()

	hub := signaling.NewHub(st, authSvc, *stunPublic)
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)

	srv := &http.Server{
		Addr:    *httpAddr,
		Handler: mux,
	}

	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		log.Println("[Server] Shutting down...")
		_ = srv.Close()
	}()

	log.Printf("[Signaling] Listening on %s (STUN advertised: %s, relay=DISABLED)", *httpAddr, *stunPublic)
	if *tlsCert != "" && *tlsKey != "" {
		if err := srv.ListenAndServeTLS(*tlsCert, *tlsKey); err != nil && err != http.ErrServerClosed {
			log.Fatalf("https server: %v", err)
		}
	} else {
		log.Println("[Signaling] WARNING: Running without TLS (use -tls-cert/-tls-key or reverse proxy TLS in production)")
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http server: %v", err)
		}
	}
}

// Command termchat-server is the central termchat server.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/eddyv73/termchat/internal/server"
)

func envStr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	if v := os.Getenv(key); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			log.Fatalf("%s: valor inválido %q (usa true o false)", key, v)
		}
		return b
	}
	return def
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			log.Fatalf("%s: valor inválido %q (se espera un número)", key, v)
		}
		return n
	}
	return def
}

// version is set at build time: -ldflags "-X main.version=1.2.3".
var version = "dev"

func main() {
	log.SetFlags(log.LstdFlags)
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Uso: termchat-server [opciones]\n     termchat-server [-data DIR] admin <orden>   (rescate; ver: termchat-server admin)\n\nOpciones (cada una también por variable de entorno):\n")
		flag.PrintDefaults()
		fmt.Fprintf(flag.CommandLine.Output(), "\nLlave maestra: variable %s (32 bytes en base64) o el archivo <data>/master.key,\nque se genera en el primer arranque.\n", server.MasterKeyEnv)
	}
	addr := flag.String("addr", envStr("TERMCHAT_ADDR", ":8443"), "dirección de escucha (env TERMCHAT_ADDR)")
	data := flag.String("data", envStr("TERMCHAT_DATA", "./data"), "directorio de datos (env TERMCHAT_DATA)")
	open := flag.Bool("open", envBool("TERMCHAT_OPEN", false), "registro abierto, sin código de invitación (env TERMCHAT_OPEN)")
	maxMB := flag.Int("max-file-mb", envInt("TERMCHAT_MAX_FILE_MB", 25), "tamaño máximo de archivo en MB (env TERMCHAT_MAX_FILE_MB)")
	certFile := flag.String("cert", envStr("TERMCHAT_CERT", ""), "certificado TLS en PEM; si falta se genera uno autofirmado (env TERMCHAT_CERT)")
	keyFile := flag.String("key", envStr("TERMCHAT_KEY", ""), "llave privada TLS en PEM (env TERMCHAT_KEY)")
	health := flag.Bool("healthcheck", false, "comprueba que el servidor local responde y termina (para Docker)")
	showVersion := flag.Bool("version", false, "muestra la versión y termina")
	flag.Parse()
	if *showVersion {
		fmt.Println("termchat-server", version)
		return
	}
	if *health {
		os.Exit(healthcheck(*addr))
	}
	if flag.Arg(0) == "admin" {
		// Operator commands work on the data directory and exit; they do
		// not start a server (see server.RunAdmin).
		if flag.NArg() == 1 {
			fmt.Print(server.AdminUsage)
			return
		}
		if err := server.RunAdmin(*data, flag.Args()[1:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "termchat-server admin:", err)
			os.Exit(1)
		}
		return
	}
	if flag.NArg() > 0 {
		log.Fatalf("argumento inesperado: %s", flag.Arg(0))
	}
	if *maxMB < 1 || *maxMB > 1024 {
		log.Fatalf("-max-file-mb debe estar entre 1 y 1024")
	}

	if err := os.MkdirAll(*data, 0o700); err != nil {
		log.Fatalf("no se pudo crear el directorio de datos: %v", err)
	}
	key, created, err := server.LoadOrCreateMasterKey(*data)
	if err != nil {
		log.Fatalf("llave maestra: %v", err)
	}
	if created {
		log.Printf("se generó una llave maestra nueva en %s/master.key; respáldala: sin ella los datos no se pueden leer", *data)
	}
	cert, created, err := server.LoadOrCreateCert(*data, *certFile, *keyFile)
	if err != nil {
		log.Fatalf("certificado TLS: %v", err)
	}
	if created {
		log.Printf("se generó un certificado autofirmado en %s/cert.pem", *data)
	}

	srv, err := server.New(server.Config{
		DataDir:          *data,
		MasterKey:        key,
		OpenRegistration: *open,
		MaxFileBytes:     int64(*maxMB) << 20,
		Logger:           log.Default(),
	})
	if err != nil {
		log.Fatalf("no se pudo iniciar el servidor: %v", err)
	}

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		srv.Close()
		log.Fatalf("no se pudo escuchar en %s: %v", *addr, err)
	}
	hs := &http.Server{
		Handler:           srv.Handler(),
		TLSConfig:         server.TLSConfig(cert),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          log.New(os.Stderr, "http: ", log.LstdFlags),
		// A non-nil empty map keeps HTTP/2 off; WebSocket needs HTTP/1.1.
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){},
	}

	log.Printf("termchat-server %s iniciado", version)
	fmt.Printf("termchat-server %s escuchando en %s\n", version, ln.Addr())
	fmt.Printf("Huella SHA-256 del certificado: %s\n", server.Fingerprint(cert))
	if *open {
		fmt.Println("Registro: abierto")
	} else {
		fmt.Println("Registro: cerrado (el primer usuario es administrador; los demás necesitan invitación)")
	}

	errc := make(chan error, 1)
	go func() { errc <- hs.ServeTLS(ln, "", "") }()

	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, syscall.SIGINT, syscall.SIGTERM)
	select {
	case sig := <-sigc:
		log.Printf("señal %v recibida; apagando", sig)
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Printf("el servidor HTTP falló: %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := hs.Shutdown(ctx); err != nil {
		hs.Close()
	}
	if err := srv.Close(); err != nil {
		log.Printf("cerrando la base de datos: %v", err)
	}
	log.Printf("servidor detenido")
}

// healthcheck does a TLS handshake against the local listener. The
// certificate is not verified: this only asks "is the server accepting
// connections", from inside the same container.
func healthcheck(addr string) int {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	d := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 3 * time.Second},
		Config:    &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	c.Close()
	return 0
}

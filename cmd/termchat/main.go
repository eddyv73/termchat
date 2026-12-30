// Command termchat is the console chat client.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/eddyv73/termchat/internal/client"
	"github.com/eddyv73/termchat/internal/ui"
)

// version is set at build time: -ldflags "-X main.version=1.2.3".
var version = "dev"

func main() {
	server := flag.String("server", "", "servidor al que conectarse, host:puerto (por defecto "+client.DefaultServer+")")
	debug := flag.String("debug", "", "modo de prueba local: entra como este usuario sin pasar por el login (solo contra localhost)")
	showVersion := flag.Bool("version", false, "muestra la versión y termina")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Uso: termchat [-server host:puerto] [-debug nombre] [-version]\n\n")
		flag.PrintDefaults()
		fmt.Fprintf(flag.CommandLine.Output(), "\nLa configuración vive en ~/.config/termchat (o en $%s).\n", client.EnvConfigDir)
		fmt.Fprintf(flag.CommandLine.Output(), "%s=0 apaga las notificaciones de escritorio.\n", client.EnvNotify)
	}
	flag.Parse()

	if *showVersion {
		fmt.Println("termchat", version)
		return
	}

	if *debug != "" {
		target := client.DefaultServer
		if *server != "" {
			target = client.NormalizeServer(*server)
		}
		if err := debugSession(target, *debug); err != nil {
			fmt.Fprintln(os.Stderr, "termchat -debug:", err)
			os.Exit(1)
		}
	}

	// Preferences of this client. Desktop notifications are on unless the
	// user turned them off in the session menu or TERMCHAT_NOTIFY=0 says so.
	settings, err := client.LoadSettings(client.ConfigDir())
	if err != nil {
		fmt.Fprintln(os.Stderr, "termchat: no se pudieron leer los ajustes guardados:", err)
	}
	opts := ui.Options{
		Server:       client.DefaultServer,
		Version:      version,
		NoNotify:     settings.NoNotify,
		NotifyLocked: client.NotifyForcedOff(),
		SaveNotify: func(on bool) error {
			s, _ := client.LoadSettings(client.ConfigDir())
			s.NoNotify = !on
			return client.SaveSettings(client.ConfigDir(), s)
		},
		Connect: func(server string) ui.Backend {
			return ui.NewClientBackend(client.New(server, client.Options{}))
		},
	}
	if *server != "" {
		opts.Server = client.NormalizeServer(*server)
	}

	// A saved session skips the login, unless another server was asked for.
	sess, err := client.LoadSession(client.ConfigDir())
	if err != nil {
		fmt.Fprintln(os.Stderr, "termchat: no se pudo leer la sesión guardada:", err)
	}
	if sess != nil && (*server == "" || opts.Server == sess.Server) {
		c := client.New(sess.Server, client.Options{})
		c.Resume(*sess)
		opts.Server = sess.Server
		opts.Resume = ui.NewClientBackend(c)
		opts.ResumeUser = sess.Username
		opts.ResumeMustChange = sess.MustChange
	}

	m := ui.New(opts)
	p := tea.NewProgram(m)
	m.SetSender(p.Send)
	if _, err := p.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "termchat:", err)
		os.Exit(1)
	}
}

// debugPassword is shared by every -debug user. Debug mode is for local
// testing only and refuses any server that is not on this machine.
const debugPassword = "termchat-debug"

// debugSession gives each -debug name its own config dir, trusts the local
// server's certificate without asking, and logs in (registering the user the
// first time) so the normal start-up finds a saved session.
func debugSession(server, name string) error {
	host, _, err := net.SplitHostPort(server)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("solo funciona contra un servidor local, no contra %s", server)
	}
	user := name
	if len(user) < 2 {
		user = "user-" + name
	}
	dir := filepath.Join(client.ConfigDir(), "debug", name)
	if err := os.Setenv(client.EnvConfigDir, dir); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c := client.New(server, client.Options{ConfigDir: dir})
	err = c.Check(ctx)
	var unknown *client.UnknownCertError
	if errors.As(err, &unknown) {
		if err = c.Trust(unknown.Fingerprint); err == nil {
			err = c.Check(ctx)
		}
	}
	if err != nil {
		return fmt.Errorf("no se pudo conectar a %s (¿está corriendo termchat-server?): %w", server, err)
	}
	if _, err := c.Login(ctx, user, debugPassword); err == nil {
		return nil
	}
	if _, err := c.Register(ctx, user, debugPassword, ""); err != nil {
		return fmt.Errorf("no se pudo entrar ni registrar a %q (el servidor debe correr con -open): %w", user, err)
	}
	return nil
}

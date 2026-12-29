package server

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"text/tabwriter"
)

// AdminUsage is the help text of the operator commands.
const AdminUsage = `Uso: termchat-server [-data DIR] admin <orden>

Órdenes de rescate; trabajan directamente sobre el directorio de datos y se
pueden usar con el servidor en marcha:

  list-users                 lista las cuentas
  set-admin USUARIO on|off   da o quita el rol de administrador del servidor
  reset-password USUARIO     genera una contraseña temporal y cierra sus sesiones
  disable USUARIO            deshabilita la cuenta y cierra sus sesiones
  enable USUARIO             vuelve a habilitar la cuenta
  revoke-sessions USUARIO    cierra todas las sesiones de la cuenta
`

// adminApplied tells the operator when a running server picks the change up.
const adminApplied = "Un servidor en marcha aplica el cambio en unos segundos; no hace falta reiniciarlo."

// RunAdmin executes one operator command (the arguments after "admin")
// against the database in dataDir and writes the result to out.
//
// It only touches the database, through short transactions, so it is safe
// while the server is running. The server never caches credentials: HTTP
// requests see the change immediately, and open WebSockets are reconciled
// within Config.SyncInterval (2 seconds by default).
func RunAdmin(dataDir string, args []string, out io.Writer) error {
	return runAdmin(dataDir, args, out, DefaultArgon)
}

func runAdmin(dataDir string, args []string, out io.Writer, argon ArgonParams) error {
	if len(args) == 0 {
		return errors.New("falta la orden\n\n" + AdminUsage)
	}
	cmd, rest := args[0], args[1:]
	want := map[string]int{"list-users": 0, "set-admin": 2, "reset-password": 1, "disable": 1, "enable": 1, "revoke-sessions": 1}
	n, known := want[cmd]
	if !known {
		return fmt.Errorf("orden desconocida: %s\n\n%s", cmd, AdminUsage)
	}
	if len(rest) != n {
		return fmt.Errorf("%s: número de argumentos incorrecto\n\n%s", cmd, AdminUsage)
	}
	var on bool
	if cmd == "set-admin" {
		switch rest[1] {
		case "on":
			on = true
		case "off":
		default:
			return fmt.Errorf("set-admin: se esperaba on u off, no %q", rest[1])
		}
	}

	path := filepath.Join(dataDir, dbFileName)
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("no hay base de datos en %s (revisa -data o TERMCHAT_DATA)", dataDir)
		}
		return err
	}
	db, err := openDB(path)
	if err != nil {
		return fmt.Errorf("abriendo la base de datos: %w", err)
	}
	defer db.Close()
	// Never migrate from here: an older server could be running on it.
	v, err := dbVersion(db)
	if err != nil {
		return err
	}
	if v != schemaVersion {
		return fmt.Errorf("la base de datos tiene el esquema %d y este programa usa el %d; arranca primero el servidor de esta versión para que la actualice", v, schemaVersion)
	}

	if cmd == "list-users" {
		accounts, err := dbAccounts(db)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tUSUARIO\tADMIN\tESTADO\tSESIONES")
		for _, a := range accounts {
			admin, state := "no", "activa"
			if a.Admin {
				admin = "sí"
			}
			switch {
			case a.Disabled:
				state = "deshabilitada"
			case a.MustChange:
				state = "debe cambiar la contraseña"
			}
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%d\n", a.ID, a.Name, admin, state, a.Sessions)
		}
		return tw.Flush()
	}

	u, err := dbUserByName(db, rest[0])
	if errors.Is(err, errNoSuchUser) {
		return fmt.Errorf("no existe el usuario %q (usa: admin list-users)", rest[0])
	}
	if err != nil {
		return err
	}
	switch cmd {
	case "set-admin":
		changed, err := dbSetAdmin(db, u.ID, on)
		if err != nil {
			return cliErr(err)
		}
		switch {
		case !changed && on:
			fmt.Fprintf(out, "%s ya era administrador.\n", u.Name)
			return nil
		case !changed:
			fmt.Fprintf(out, "%s no era administrador.\n", u.Name)
			return nil
		case on:
			fmt.Fprintf(out, "%s ahora es administrador del servidor.\n", u.Name)
		default:
			fmt.Fprintf(out, "%s ya no es administrador del servidor.\n", u.Name)
		}
	case "disable", "enable":
		off := cmd == "disable"
		changed, err := dbSetDisabled(db, u.ID, off)
		if err != nil {
			return cliErr(err)
		}
		switch {
		case !changed && off:
			fmt.Fprintf(out, "La cuenta %s ya estaba deshabilitada.\n", u.Name)
			return nil
		case !changed:
			fmt.Fprintf(out, "La cuenta %s ya estaba habilitada.\n", u.Name)
			return nil
		case off:
			fmt.Fprintf(out, "Cuenta %s deshabilitada; sus sesiones quedaron cerradas.\n", u.Name)
		default:
			fmt.Fprintf(out, "Cuenta %s habilitada.\n", u.Name)
		}
	case "reset-password":
		temp, err := newTempPassword()
		if err != nil {
			return err
		}
		hash, err := hashPassword(argon, temp)
		if err != nil {
			return err
		}
		revoked, err := dbResetPassword(db, u.ID, hash)
		if err != nil {
			return cliErr(err)
		}
		fmt.Fprintf(out, "Contraseña temporal de %s: %s\n", u.Name, temp)
		fmt.Fprintf(out, "Sesiones cerradas: %d. Tendrá que cambiarla al iniciar sesión.\n", revoked)
		if u.Disabled {
			fmt.Fprintf(out, "Aviso: la cuenta sigue deshabilitada (usa: admin enable %s).\n", u.Name)
		}
	case "revoke-sessions":
		revoked, err := dbRevokeSessions(db, u.ID, 0)
		if err != nil {
			return cliErr(err)
		}
		fmt.Fprintf(out, "Sesiones de %s cerradas: %d.\n", u.Name, revoked)
	}
	fmt.Fprintln(out, adminApplied)
	return nil
}

// cliErr shows client-safe errors by their message alone.
func cliErr(err error) error {
	var ae *apiErr
	if errors.As(err, &ae) {
		return errors.New(ae.Msg)
	}
	return err
}

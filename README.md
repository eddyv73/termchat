# termchat

Chat de consola con un servidor central: grupos, mensajes directos y archivos,
con una interfaz de terminal que se usa con mouse o con teclado.

> Proyecto en desarrollo. No ha sido auditado; no lo uses todavía para nada
> sensible ni lo expongas a internet sin revisarlo.

## Qué hace

- Grupos y mensajes directos, con historial, no leídos y presencia.
- Mensajes de varias líneas, responder citando, editar los propios y marcas de
  lectura (`✓` enviado, `✓✓` leído por todos).
- Búsqueda en un chat o en todos, sin distinguir mayúsculas ni acentos.
- Envío de archivos; las imágenes PNG, JPG, GIF, WebP y BMP se pueden ver en un
  popup dibujado con caracteres de bloque.
- Campana y notificación de escritorio al llegar mensajes; se silencia todo
  (`F2`) o un chat concreto (`F3`).
- Mouse: clic, clic derecho con menú contextual y rueda. Todo tiene atajo de teclado.
- TLS 1.3 en tránsito; texto de mensajes y archivos cifrados en disco
  (XChaCha20-Poly1305); contraseñas con argon2id.
- El cifrado lo hace el servidor: quien lo administra puede leer los mensajes.
  No es cifrado de extremo a extremo.

## Instalar

Con el instalador (macOS y Linux), que baja la última versión publicada,
verifica su suma y deja `termchat` y `termchat-server` en `~/.local/bin`:

```
curl -fsSL https://raw.githubusercontent.com/eddyv73/termchat/main/scripts/install.sh | sh
```

A mano: descarga el archivo de tu sistema desde
[Releases](https://github.com/eddyv73/termchat/releases) (hay para macOS, Linux
y Windows, en amd64 y arm64) y descomprímelo.

Con Go:

```
go install github.com/eddyv73/termchat/cmd/termchat@latest
```

El servidor también se publica como imagen: `ghcr.io/eddyv73/termchat-server`.

## Compilar

Requiere Go 1.27 o más reciente.

```
go build -o bin/termchat-server ./cmd/termchat-server
go build -o bin/termchat ./cmd/termchat
```

## Usar

```
bin/termchat-server -addr 127.0.0.1:8443 -data ./data
bin/termchat -server localhost:8443
```

- El servidor genera un certificado autofirmado y una llave maestra en la
  carpeta de datos, e imprime la huella del certificado. El cliente la muestra
  la primera vez para que la confirmes.
- El primer usuario que se registra es administrador. Los demás necesitan un
  código de invitación, salvo que el servidor corra con `-open`.
- Respalda `data/master.key`: sin ella los mensajes guardados no se pueden leer.

Atajos principales (`F1` los muestra todos):

| Tecla | Acción |
|---|---|
| `enter` | enviar |
| `alt+enter`, `ctrl+j` | salto de línea |
| `r` / `e` / `o` sobre un mensaje | responder / editar / ir al mensaje citado |
| `ctrl+e` | editar tu último mensaje |
| `ctrl+f` | buscar |
| `ctrl+n` | nuevo grupo o mensaje directo |
| `ctrl+o` | adjuntar archivo |
| `ctrl+g` | miembros y administración del grupo |
| `ctrl+s` | sesión, contraseña, usuarios y ajustes |
| `F2` / `F3` | silenciar todo / silenciar este chat |

Las notificaciones de escritorio se apagan desde `ctrl+s` o con
`TERMCHAT_NOTIFY=0`.

Para probar con varios usuarios en la misma máquina, contra un servidor local
con `-open`:

```
bin/termchat -debug a
bin/termchat -debug b
```

## Docker

```
docker compose up -d --build
docker compose logs termchat    # muestra la huella del certificado
```

- Los datos (base de datos, archivos, certificado y llave maestra) viven en el
  volumen `termchat-data`. `docker compose down` los conserva; `down -v` los borra.
- Ajustes por variable de entorno o en un archivo `.env`:
  - `TERMCHAT_BIND`: interfaz donde se publica el puerto. Por defecto `0.0.0.0`
    (accesible desde la red); usa `127.0.0.1` para pruebas en tu máquina.
  - `TERMCHAT_PORT`: puerto en el host, por defecto `8443`.
  - `TERMCHAT_OPEN`: `true` para registro abierto sin invitación.
- El contenedor corre sin root, con sistema de archivos de solo lectura y un
  healthcheck (`termchat-server -healthcheck`).

## Cuentas y administración

- **Tu cuenta:** desde el menú de sesión (`ctrl+s`) cambias tu contraseña y ves
  o cierras tus sesiones abiertas. Una sesión sin uso caduca a los 30 días.
- **Administrador del servidor:** crea invitaciones, da o quita el rol de
  administrador, desactiva cuentas y restablece contraseñas (entrega una clave
  temporal que el usuario debe cambiar al entrar).
- **Administrador de grupo:** quien crea un grupo puede renombrarlo, quitar
  miembros y nombrar más administradores.

Rescate desde la consola del servidor, por ejemplo si nadie puede entrar como
administrador. Funciona con el servidor encendido:

```
termchat-server -data ./data admin list-users
termchat-server -data ./data admin set-admin USUARIO on
termchat-server -data ./data admin reset-password USUARIO
termchat-server -data ./data admin disable USUARIO      # o enable
termchat-server -data ./data admin revoke-sessions USUARIO
```

Con Docker: `docker exec <contenedor> /termchat-server admin list-users`.

Al actualizar, el servidor migra la base de datos al arrancar y antes guarda
una copia en `termchat.db.v0.bak`. La versión anterior no puede abrir una base
ya migrada.

## Estructura

```
cmd/termchat-server   servidor
cmd/termchat          cliente de consola
internal/proto        protocolo compartido
internal/server       cuentas, conversaciones, almacenamiento, cifrado
internal/client       conexión del cliente
internal/ui           interfaz (Bubble Tea v2)
poc/                  primera prueba de concepto, chat directo de IP a IP
docs/                 documento de diseño
```

## Pruebas

```
go test ./...
```

## Publicar una versión

Cada push a `main` y cada pull request corre formato, `go vet`, pruebas con
detector de carreras, compilación para los seis sistemas y la construcción de
la imagen Docker (`.github/workflows/ci.yml`).

Para publicar, sube una etiqueta de versión:

```
git tag v0.1.0
git push origin v0.1.0
```

Eso corre las pruebas y, si pasan, crea el Release en GitHub con los binarios
y sus sumas de verificación (GoReleaser) y publica la imagen del servidor en
`ghcr.io/eddyv73/termchat-server` para amd64 y arm64
(`.github/workflows/release.yml`).

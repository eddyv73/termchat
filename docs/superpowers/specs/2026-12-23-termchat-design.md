# termchat — diseño

Fecha original: 2026-12-23 · Actualizado: 2026-12-29 · Estado: construido (v0.1.0 publicada; v0.2 en curso)

Este documento describe el diseño tal como quedó construido. El contrato
exacto entre servidor y cliente está en `internal/proto/proto.go`, que es la
referencia cuando este texto y el código difieran.

## Intención

Un chat de consola donde la gente platique en grupos y mensajes directos,
contra un servidor central que cualquiera pueda hostear. Arranca como grupo
cerrado; la idea es que después sea abierto.

## Metas

- Servidor central que recibe, guarda y reparte mensajes.
- Cliente de consola con usuarios, grupos y mensajes directos.
- Texto y archivos, con vista previa de imágenes dentro de la terminal.
- Todo cifrado en tránsito y en disco.
- Interfaz usable por completo con mouse (clic, clic derecho, rueda) y también con teclado.
- Un binario o un contenedor y una carpeta de datos bastan para montar el servidor.

## Fuera de alcance

- Emojis (sin selector, sin códigos `:así:`, sin reacciones). No se filtra el
  texto que alguien pegue.
- Federación entre servidores y P2P (ver `docs/research/`).
- Cifrado de extremo a extremo: se deja preparado (cada usuario sube una llave
  pública X25519 al registrarse), no está construido.
- Clientes web o móvil, llamadas, hilos, bots.

## Lo que sería un fracaso

- Que algo viaje o se guarde en claro.
- Que la interfaz dependa del mouse y no se pueda usar solo con teclado.
- Que montar el servidor requiera más que un binario (o un contenedor) y una carpeta de datos.

## Enfoques considerados

1. **Servidor central + clientes de consola** — elegido. Simple, historial y
   grupos fáciles; cada comunidad vive en su servidor.
2. **Federado (estilo Matrix)** — más libre, mucho más trabajo, sin beneficio
   mientras haya un solo servidor.
3. **P2P híbrido (libp2p)** — sin dueño central, pero más frágil en red y
   complica mensajes a desconectados.

Antes de esto existió un POC de IP a IP entre dos personas, que se conserva en `poc/`.

## Arquitectura

Un repositorio Go (`github.com/eddyv73/termchat`), dos binarios:

```
cmd/termchat-server   servidor (y subcomandos `admin` de rescate)
cmd/termchat          cliente de consola
internal/proto        contrato del protocolo, compartido
internal/server       cuentas, conversaciones, almacenamiento, archivos
internal/client       conexión, sesión y confianza en el certificado
internal/ui           interfaz (Bubble Tea v2)
```

- **Transporte:** WebSocket sobre TLS 1.3, mensajes JSON. Registro, login,
  contraseña y archivos por HTTPS en el mismo puerto.
- **Datos:** SQLite (WAL) en un solo archivo; archivos subidos en una carpeta
  al lado. El esquema avanza con migraciones numeradas (`PRAGMA user_version`)
  y el servidor respalda la base antes de migrar.

## Cuentas y sesiones

- Registro con usuario y contraseña (argon2id).
- Modo cerrado por defecto: registrarse exige un código de invitación de un
  solo uso que genera un admin. Modo abierto: opción `-open` del servidor.
- El primer usuario registrado es admin del servidor.
- Una sesión es un token (guardado como hash en el servidor y en
  `~/.config/termchat/` con permisos 0600 en el cliente). Caduca a los 30 días
  sin uso; el usuario puede ver y cerrar sus sesiones.
- Cambiar la contraseña cierra las demás sesiones.
- Un admin puede restablecer la contraseña de alguien (contraseña temporal con
  cambio obligatorio), desactivar cuentas y dar o quitar el rol de admin.
  Siempre queda al menos un admin activo.
- Rescate sin interfaz: `termchat-server admin list-users | set-admin |
  reset-password | disable | revoke-sessions`.

## Conversaciones

Se presentan como en WhatsApp o Signal, no como canales de IRC.

- **Grupos:** privados; se entra por invitación de un miembro. Quien lo crea es
  su admin; los admins de grupo renombran, sacan miembros y nombran más admins.
- **`general`:** un grupo que existe siempre; todos entran al registrarse y
  nadie puede salir ni ser expulsado.
- **Directos:** entre dos usuarios.
- El protocolo conserva además canales públicos (`KindChannel`), que la
  interfaz muestra como grupos y no permite crear; quedan para comunidades
  abiertas más adelante.
- El servidor guarda el historial. El cliente pide los últimos 50 mensajes al
  abrir una conversación y más al subir.
- No leídos por conversación, presencia y "está escribiendo…".

## Mensajes

- Texto de hasta 4000 caracteres, con saltos de línea.
- Responder citando otro mensaje; editar los propios (solo texto); borrar los
  propios (o cualquiera, si eres admin del servidor).
- Marcas de lectura: `✓` enviado, `✓✓` cuando todos los demás miembros lo leyeron.
- Búsqueda en un chat o en todos; la hace el servidor sobre los mensajes
  descifrados, ignorando mayúsculas y acentos.
- Silenciar un chat concreto (se guarda en el servidor y sigue al usuario
  entre dispositivos).

## Archivos e imágenes

- Límite de 25 MB por archivo (configurable).
- En el chat aparecen como una línea con nombre y tamaño; clic o Enter los
  descarga a `~/Downloads/termchat/`.
- Las imágenes (PNG, JPG, GIF, WebP, BMP) abren un popup con vista previa
  dibujada en caracteres de medio bloque, que funciona en cualquier terminal
  con color.

## Cifrado

Cifra el servidor; no es de extremo a extremo.

- En tránsito: TLS 1.3 siempre. Sin certificado propio, el servidor genera uno
  autofirmado y el cliente fija su huella la primera vez que conecta.
- En disco: cuerpo de mensajes, nombres y contenido de archivos cifrados con
  XChaCha20-Poly1305 y una llave maestra que el servidor lee de variable de
  entorno o archivo.
- Contraseñas con argon2id; tokens e invitaciones guardados como hash.
- Límite conocido: quien administra el servidor puede leer los mensajes.

## Interfaz

```
┌ termchat ─ eddy ● ─────────────────────────────────────────────────────┐
│ GRUPOS         │ general · 12 miembros                      [archivos] │
│ ◆ general    3 │───────────────────────────────────────────────────────│
│   ana: ya qu…  │  ana                                                  │
│ ◆ equipo       │  ya quedó el servidor?  14:01                         │
│ DMS            │                                                       │
│ ● ana          │                       sí, corriendo en horde  14:02 ✓✓│
│ ○ luis         │  luis                                                 │
│                │  ▤ notas.pdf · 220 KB  14:03                          │
│ [+ nuevo]      │  ana está escribiendo…                                │
│                │───────────────────────────────────────────────────────│
│                │ › Escribe un mensaje                        [adjuntar]│
└────────────────┴───────────────────────────────────────────────────────┘
```

- **Lista de chats:** secciones `GRUPOS` y `DMS`, cada una ordenada por
  actividad reciente, con vista previa del último mensaje y contador de no leídos.
- **Burbujas:** las propias a la derecha, las ajenas a la izquierda; en grupos,
  el nombre de quien escribe va dentro de la burbuja con un color por usuario.
- **Clic:** cambia de conversación, pulsa botones, abre archivos e imágenes.
- **Clic derecho:** menú contextual según dónde caiga (mensaje, usuario, conversación).
- **Rueda:** desplaza el historial o la lista.
- Todo tiene equivalente de teclado; `F1` muestra los atajos.
- Con el mouse capturado, seleccionar texto del terminal pide mantener Shift
  (u Option en macOS); por eso el menú trae "copiar texto".
- **Avisos:** campana de la terminal y notificación de escritorio al llegar un
  mensaje a un chat que no se está viendo; `F2` silencia todo. El título de la
  ventana muestra los no leídos.

## Distribución y despliegue

- **Docker:** imagen distroless sin root, con chequeo de salud propio
  (`termchat-server -healthcheck`); `compose.yml` con un volumen para datos.
- **Versiones:** una etiqueta `v*` dispara GoReleaser (binarios para Mac,
  Linux y Windows en amd64 y arm64, con sumas) y publica la imagen en
  `ghcr.io/eddyv73/termchat-server`.
- **Instalación:** `scripts/install.sh`, `go install`, o los binarios del Release.
- **Pruebas en CI:** formato, `vet`, pruebas con detector de carreras,
  compilación cruzada e imagen Docker en cada push.

## Pruebas

- Servidor: cuentas, permisos, cifrado en disco, archivos, migraciones.
- Cliente: protocolo contra un servidor falso y una prueba de punta a punta
  contra un servidor real (`TERMCHAT_TEST_SERVER`).
- Interfaz: pruebas de modelo (clics y teclas producen el estado y el dibujo esperados).
- No hay prueba automática del aspecto en una terminal real.

## Decisiones tomadas por Claude (revisables)

- Go para servidor y cliente; WebSocket + JSON; SQLite.
- Cifrado del lado del servidor en vez de extremo a extremo.
- Límite de 25 MB, historial de 50 en 50, primer usuario = admin.
- Grupos solo por invitación; los canales públicos quedan ocultos en la interfaz.
- Búsqueda y fragmentos de respuesta resueltos en el servidor (habrá que
  moverlos al cliente si se añade extremo a extremo).

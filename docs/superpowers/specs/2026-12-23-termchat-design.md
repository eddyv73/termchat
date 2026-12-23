# termchat — diseño

Fecha: 2026-12-23 · Estado: pendiente de aprobación

## Intención

Un chat de consola donde la gente platique en canales, grupos y mensajes
directos, contra un servidor central que cualquiera pueda hostear. Arranca
como grupo cerrado; la idea es que después sea abierto.

## Metas

- Servidor central que recibe, guarda y reparte mensajes.
- Cliente de consola con usuarios, canales generales, grupos y mensajes directos.
- Texto y archivos.
- Todo cifrado en tránsito y en disco.
- Interfaz usable por completo con mouse (clic, clic derecho, rueda) y también con teclado.
- Corre local primero; después se dockeriza.

## Fuera de alcance

- Emojis (sin selector, sin códigos `:así:`, sin reacciones).
- Imágenes como tal: una imagen se manda como cualquier archivo, sin vista previa.
- Federación entre servidores y P2P.
- Cifrado de extremo a extremo (se deja preparado, no se construye).
- Clientes web o móvil, llamadas, hilos, bots.

## Lo que sería un fracaso

- Que algo viaje o se guarde en claro.
- Que la interfaz dependa del mouse y no se pueda usar solo con teclado.
- Que montar el servidor requiera más que un binario (o un contenedor) y un archivo de datos.

## Enfoques considerados

1. **Servidor central + clientes de consola** — elegido por el usuario. Simple,
   historial y grupos fáciles; cada comunidad vive en su servidor.
2. **Federado (estilo Matrix)** — más libre, mucho más trabajo, sin beneficio
   mientras haya un solo servidor.
3. **P2P híbrido (libp2p)** — sin dueño central, pero más frágil en red y
   complica mensajes a desconectados.

## Arquitectura

Un repositorio Go, dos binarios:

```
cmd/termchat-server   servidor
cmd/termchat          cliente de consola
internal/proto        mensajes del protocolo, compartidos
internal/server       cuentas, salas, almacenamiento, archivos
internal/client       conexión y estado local
internal/ui           interfaz (Bubble Tea v2)
```

- **Transporte:** WebSocket sobre TLS 1.3, mensajes JSON. Archivos por HTTPS
  (subida/descarga) en el mismo puerto.
- **Datos:** SQLite en un solo archivo; archivos subidos en una carpeta al lado.
- El POC de IP a IP se reemplaza; se conserva el estilo de burbujas.

## Cuentas

- Registro con usuario + contraseña. Contraseñas con argon2id.
- Modo cerrado (por defecto): registrarse exige un código de invitación que
  genera un admin. Modo abierto: una opción del servidor.
- El primer usuario registrado es admin.
- Sesión por token; el cliente lo guarda en `~/.config/termchat/` con permisos 0600.
- Al registrarse, el cliente genera un par de llaves y sube la pública. Hoy no
  se usa; es la base para extremo a extremo en directos más adelante.

## Conversaciones

- **Canales:** públicos dentro del servidor; cualquiera puede verlos y unirse.
  `#general` existe siempre y todos entran al registrarse.
- **Grupos:** privados; se entra solo por invitación de un miembro.
- **Directos:** entre dos usuarios.
- El servidor guarda el historial. El cliente pide los últimos 50 mensajes al
  abrir una conversación y más al subir.
- No leídos por conversación, presencia (en línea / desconectado), "está escribiendo…".

## Archivos

- Límite de 25 MB por archivo (configurable).
- En el chat aparecen como una línea: nombre, tamaño, quién lo mandó.
- Clic o Enter sobre esa línea lo descarga a `~/Downloads/termchat/`.

## Cifrado

Decisión propuesta (pendiente de confirmar): **cifra el servidor**.

- En tránsito: TLS 1.3 siempre. En local, el servidor genera un certificado
  autofirmado y el cliente fija su huella la primera vez que conecta.
- En disco: cuerpo de mensajes y archivos cifrados con XChaCha20-Poly1305,
  con una llave maestra que el servidor lee de una variable de entorno o archivo.
- Contraseñas argon2id; tokens guardados como hash.
- Límite conocido: quien administra el servidor puede leer los mensajes.

## Interfaz

```
┌ termchat ─ eddy ● ─────────────────────────────────────────────────────┐
│ CANALES        │ # general · 12 miembros                    [archivos] │
│ # general    3 │───────────────────────────────────────────────────────│
│ # dev          │  ana · 14:01                                          │
│ GRUPOS         │  ya quedó el servidor?                                │
│ ◆ equipo       │                                                       │
│ DIRECTOS       │                              sí, corriendo en local   │
│ ● ana          │                                              14:02 ✓  │
│ ○ luis         │  luis · 14:03                                         │
│                │  ▤ notas.pdf · 220 KB                                 │
│ [+ nuevo]      │  ana está escribiendo…                                │
│                │───────────────────────────────────────────────────────│
│                │ › Escribe un mensaje                         [adjuntar]│
└────────────────┴───────────────────────────────────────────────────────┘
```

Mouse:

- **Clic** en la barra lateral: cambia de conversación. Clic en el encabezado
  de la conversación: abre panel de miembros/información. Clic en `[+ nuevo]`,
  `[adjuntar]`, `[archivos]`: su acción. Clic en un archivo: lo descarga.
- **Clic derecho**: menú contextual según dónde caiga —
  mensaje (copiar texto, borrar si es tuyo), usuario (mensaje directo, invitar
  a grupo), conversación (salir, silenciar, marcar leída).
- **Rueda:** desplaza el historial o la barra lateral.
- Todo lo anterior tiene equivalente de teclado (Tab entre paneles, flechas,
  Enter, una tecla para abrir el menú contextual).
- Consecuencia: con el mouse capturado, seleccionar texto del terminal requiere
  mantener Shift (u Option en macOS). Por eso el menú trae "copiar texto".

## Docker (después)

Dockerfile del servidor y un `compose.yml` con un volumen para la base de
datos, los archivos y la llave maestra.

## Pruebas

- Servidor: pruebas de cuentas, permisos de canal/grupo/directo, cifrado en
  disco (lo guardado no contiene el texto en claro), subida/descarga.
- Integración: dos clientes de prueba contra un servidor en memoria.
- Interfaz: pruebas de modelo (clics y teclas producen el estado esperado).

## Decisiones tomadas por Claude (revisables)

- Go para servidor y cliente; WebSocket + JSON; SQLite.
- Cifrado del lado del servidor en vez de extremo a extremo.
- "Sin emojis" = no hay funciones de emoji; no se filtra el texto que alguien pegue.
- Límite de 25 MB, historial de 50 en 50, primer usuario = admin.
- Canales visibles para todos en el servidor; grupos por invitación.

## Queda a criterio de quien construya

Esquema exacto de la base de datos, nombres de mensajes del protocolo,
atajos de teclado concretos, colores.

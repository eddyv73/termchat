# termchat

Chat de consola con un servidor central: grupos, mensajes directos y archivos,
con una interfaz de terminal que se usa con mouse o con teclado.

> Proyecto en desarrollo. No ha sido auditado; no lo uses todavía para nada
> sensible ni lo expongas a internet sin revisarlo.

## Qué hace

- Grupos y mensajes directos, con historial, no leídos y presencia.
- Envío de archivos; las imágenes PNG, JPG y GIF se pueden ver en un popup
  dibujado con caracteres de bloque.
- Mouse: clic, clic derecho con menú contextual y rueda. Todo tiene atajo de teclado.
- TLS 1.3 en tránsito; texto de mensajes y archivos cifrados en disco
  (XChaCha20-Poly1305); contraseñas con argon2id.
- El cifrado lo hace el servidor: quien lo administra puede leer los mensajes.
  No es cifrado de extremo a extremo.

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

Para probar con varios usuarios en la misma máquina, contra un servidor local
con `-open`:

```
bin/termchat -debug a
bin/termchat -debug b
```

## Docker

Hay un `Dockerfile` y un `compose.yml` para el servidor. Todavía no se han probado.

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

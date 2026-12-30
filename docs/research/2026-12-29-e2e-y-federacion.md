# termchat: cifrado de extremo a extremo y "chat libre"

Fecha: 2026-12-29 · Estado: investigación, nada de esto está construido ni decidido

Cómo leer este documento: el resumen y la ruta por etapas están al principio.
Después vienen las comparaciones, el boceto concreto para este código, los
riesgos, las decisiones que le tocan al dueño del proyecto y las fuentes.

Sobre la verificación: los datos de versiones, fechas, licencias y auditorías
se leyeron el 2026-12-29 en las fuentes primarias enlazadas (repositorios,
proxy de Go, pkg.go.dev, blogs oficiales). Lo que no se pudo confirmar está
marcado como **sin verificar** y repetido en la sección 7. La API de
`crypto/hpke` se confirmó además en el Go 1.27.5 instalado en esta máquina.

---

## 1. Resumen

**Recomendación.** Construir primero un cifrado de extremo a extremo (E2E)
*sencillo y estático*, hecho solo con la biblioteca estándar de Go, empezando
por los mensajes directos y después los grupos privados. Para "libre", quedarse
con un servidor por comunidad que cualquiera pueda montar, y hacer que el
cliente pueda estar en varios servidores a la vez. No federar todavía.

Por qué esta y no "hacerlo como Signal":

- No existe hoy una biblioteca del protocolo de Signal, de Olm/Megolm ni de MLS
  que sea a la vez Go puro, con licencia compatible, mantenida y auditada. Las
  opciones serias son Rust y obligan a usar cgo, lo que rompe el binario
  estático y la compilación cruzada a seis sistemas que el proyecto ya tiene
  (`CGO_ENABLED=0` en `.goreleaser.yaml`, `Dockerfile` y CI).
- Escribir un Double Ratchet o un MLS propio es justo el tipo de código donde
  un error invisible deja todo expuesto. La biblioteca de MLS más usada tuvo un
  hallazgo de severidad alta en su auditoría de 2026.
- La biblioteca estándar de Go sí trae las piezas (HPKE con variante híbrida
  poscuántica, Ed25519, X25519, ML-KEM), y sus primitivas fueron auditadas por
  Trail of Bits en 2025. Con ellas se arma un diseño pequeño, que una persona
  puede entender completo.
- El diseño estático cumple la meta principal: **quien administra el servidor
  deja de poder leer** mensajes directos, grupos y archivos. Lo que no da es
  *secreto hacia adelante* ni *recuperación tras compromiso* (se explican en la
  sección 2). Hay que decirlo así a los usuarios.

**Ruta por etapas**

| Etapa | Qué se construye | Resultado |
|---|---|---|
| 1 | Identidad criptográfica por usuario, directorio de llaves, huellas y confianza al primer uso, frase de recuperación | Base para todo lo demás; todavía no cifra nada |
| 2 | E2E en mensajes directos: llave de conversación envuelta a cada participante, mensajes firmados, archivos cifrados en el cliente | El servidor ya no lee los directos |
| 3 | E2E en grupos privados: rotación de llave al salir alguien, cambios de membresía firmados; búsqueda, respuestas y vistas previas pasan al cliente | El servidor ya no lee los grupos |
| 4 | Cliente multiservidor (varias cuentas en una sola interfaz) | "Libre" en el sentido de que cada comunidad tiene su servidor y uno puede estar en varias |
| 5 (solo si hay demanda real) | Identidad portable entre servidores, o federación mínima por lista de servidores permitidos | Hablar con gente de otro servidor |

**Qué no construir**

- Un Double Ratchet, X3DH/PQXDH o MLS escritos a mano.
- libsignal por cgo (AGPL, sin soporte fuera de Signal, rompe el binario estático).
- Federación Matrix implementada dentro de este servidor.
- libp2p / P2P.
- E2E en canales públicos como `general`: mientras cualquiera pueda entrar y
  el servidor decida quién es miembro, el cifrado no protegería nada. Se quedan
  con cifrado del servidor y una etiqueta clara de "no es E2E".

**Advertencia que aplica a todo el documento.** Nada de esto estaría auditado.
Usar primitivas auditadas no vuelve auditado el protocolo que se arma con ellas.
La sección 5 dice qué se puede y qué no se puede prometer a los usuarios.

---

## 2. Pregunta 1: cifrado de extremo a extremo

### 2.1 De dónde se parte

- Cada usuario genera un par X25519 al registrarse (`internal/client/client.go`,
  guardado en `~/.config/termchat/keys/<usuario>@<servidor>.x25519`). La parte
  pública va en `RegisterReq.PubKey` y se guarda en `users.pubkey`. Nadie la usa.
- Esa llave sirve de poco tal cual: existe solo en la máquina donde se hizo el
  registro (un segundo dispositivo no la tiene), no hay llave de firma, y nadie
  ha verificado nunca la que guarda el servidor.
- El servidor cifra en disco con una llave maestra (`internal/server/crypto.go`,
  XChaCha20-Poly1305). Protege contra robo del disco, no contra el administrador.
- El servidor hace cosas que requieren leer el texto: búsqueda (`cmdSearch`),
  recorte de respuestas (`replySnippet` en `store.go`), vista previa del último
  mensaje (`Conversation.Last`), limpieza de caracteres de control.
- El cliente no guarda historial local: todo se pide al servidor.
- La contraseña viaja al servidor en `LoginReq`, así que **no** se puede
  derivar de ella ninguna llave que el servidor no deba conocer.

Dos términos que se usan abajo:

- **Secreto hacia adelante**: si hoy roban tus llaves, los mensajes *anteriores*
  siguen protegidos, porque las llaves con que se cifraron ya se borraron.
- **Recuperación tras compromiso**: si te roban las llaves y después el atacante
  pierde acceso, la conversación *vuelve a ser segura* sola, porque las llaves
  se renuevan con material que el atacante no tiene.

### 2.2 Comparación

| Diseño | Secreto hacia adelante | Recuperación tras compromiso | Bibliotecas en Go puro | Esfuerzo aquí | Veredicto |
|---|---|---|---|---|---|
| Signal: X3DH/PQXDH + Double Ratchet | Sí, por mensaje | Sí | Ninguna que sea mantenida, con licencia permisiva y auditada | Muy alto | No |
| Olm/Megolm (Matrix) | Olm sí; Megolm parcial | Olm sí; Megolm solo al rotar sesión | `goolm` dentro de mautrix-go, sin auditar | Alto | No |
| MLS (RFC 9420) | Sí | Sí, por época | Dos muy nuevas, sin auditar, de un solo autor | Alto, más un servicio de entrega estricto | Vigilar, no adoptar todavía |
| Estático: llave por conversación envuelta a cada miembro | No (solo por rotación) | No (solo por rotación) | Biblioteca estándar | Medio | **Recomendado** |
| Noise | Por sesión interactiva | No | `flynn/noise` | No aplica | No encaja |

#### Signal: X3DH/PQXDH + Double Ratchet

Es la referencia: acuerdo inicial de llaves que funciona con el otro
desconectado, y un "trinquete" que cambia la llave en cada mensaje. Desde 2023
el acuerdo inicial es híbrido poscuántico (PQXDH) y desde octubre de 2025 el
trinquete también (SPQR, "Triple Ratchet").

Estado de las opciones para Go:

- **libsignal oficial** ([signalapp/libsignal](https://github.com/signalapp/libsignal)):
  Rust, v0.110.0 del 2026-12-18, AGPL-3.0. Solo ofrece Java, Swift y TypeScript,
  y su README dice que el uso fuera de Signal no tiene soporte. No hay enlace
  oficial para Go. Auditoría externa del código: sin verificar.
- **Por cgo**: el único ejemplo real es `libsignalgo`, paquete interno del
  puente [mautrix/signal](https://github.com/mautrix/signal/tree/main/pkg/libsignalgo)
  (AGPL-3.0). Enlaza una biblioteca estática `libsignal_ffi.a` compilada desde
  Rust. Solo hay binarios precompilados para linux/amd64, linux/arm64 y
  darwin/arm64. Para termchat significaría: activar cgo, tener una cadena de
  compilación de C y de Rust por cada uno de los seis destinos, construir a mano
  Windows y darwin/amd64, y aceptar la AGPL en todo el proyecto. El binario
  estático único se pierde.
- **Go puro**: [go.mau.fi/libsignal](https://github.com/tulir/libsignal-protocol-go)
  v0.2.3 (2026-11-04) es la única viva. Es GPL-3.0, sin auditoría, y no anuncia
  PQXDH ni SPQR (ausencia en el código: sin verificar).
  [status-im/doubleratchet](https://github.com/status-im/doubleratchet) (MIT)
  solo trae el trinquete, sin acuerdo inicial, y no tiene commits desde 2020.
  [RadicalApp/libsignal-protocol-go](https://github.com/RadicalApp/libsignal-protocol-go)
  está abandonada desde 2017.

Además, el protocolo de Signal es de dos partes. Para grupos Signal usa otra
capa ("sender keys"), y para varios dispositivos trata cada dispositivo como un
destinatario aparte. El trabajo real está ahí y en el manejo de prellaves de un
solo uso, no en el trinquete.

#### Olm/Megolm (Matrix)

Olm es un Double Ratchet para pares de dispositivos; Megolm es un trinquete de
un solo sentido por remitente para grupos, cuya llave se reparte por Olm.

- [vodozemac](https://github.com/matrix-org/vodozemac): Rust, 0.12.0 del
  2026-12-02, Apache-2.0, una auditoría de Least Authority en 2022. Sin enlaces
  para Go; cualquiera sería cgo.
- libolm (C) quedó oficialmente obsoleta el 2024-07-31, con fallos de canal
  lateral sin corregir.
- `goolm`, dentro de [mautrix-go](https://github.com/mautrix/go) v0.34.0
  (2026-12-16, MPL-2.0): implementación en Go puro, por defecto en mautrix-go
  desde esa versión. Sin auditoría conocida. Usarla fuera de Matrix parece
  posible pero no está probado ni prometido (sin verificar), y arrastra el
  módulo entero.

Lección útil del análisis académico de 2022
([Nebuchadnezzar](https://nebuchadnezzar-megolm.github.io/)): lo que rompió la
confidencialidad en Matrix no fue el trinquete, sino que **el servidor controla
la lista de miembros y de dispositivos**. Si el servidor puede añadir un
"miembro fantasma" y los clientes le envían la llave, el E2E no sirve. Esto
aplica igual al diseño recomendado y está atendido en la etapa 3.

#### MLS (RFC 9420)

Estándar del IETF para grupos (julio de 2023). Los miembros forman un árbol de
llaves; cada cambio ("commit") abre una *época* nueva. Da secreto hacia adelante
y recuperación tras compromiso con costo bajo en grupos grandes. Ya está en
producción a gran escala: RCS cifrado entre Apple y Google (en despliegue desde
mayo de 2026), llamadas de Discord, Wire, XMTP.

Estado en Go:

| Biblioteca | Versión | Licencia | Notas |
|---|---|---|---|
| [emersion/go-mls](https://github.com/emersion/go-mls) | sin etiquetas; último commit 2025-12-24 | MIT | "work-in-progress", API parcial, un año sin actividad |
| [cisco/go-mls](https://github.com/cisco/go-mls) | archivada 2026-05-25 | BSD-2 | anterior al RFC; no usar |
| [thomas-vilte/mls-go](https://github.com/thomas-vilte/mls-go) | v1.11.0 (2026-12-28) | MIT | dice cubrir casi todo el protocolo e interoperar con OpenMLS y mlspp; un solo autor; corrigió fallos graves hasta la v1.7.0 |
| [tmc/mls](https://github.com/tmc/mls) | sin etiquetas; 2026-11-28 | MIT | dice implementar todo el RFC y las suites poscuánticas en borrador; creada en septiembre de 2026; "has not been audited" |

Ninguna está auditada ni nombra usuarios en producción; sus afirmaciones de
conformidad son propias y no se verificaron de forma independiente.

Las implementaciones maduras son Rust: [OpenMLS](https://github.com/openmls/openmls)
(MIT, auditada por SRLabs en 2026 con un hallazgo alto ya corregido) y
[mls-rs](https://github.com/awslabs/mls-rs) de AWS (Apache-2.0/MIT, sin
auditoría completa según su README). Usarlas desde Go exige cgo, o compilarlas
a WebAssembly y ejecutarlas con wazero; de esto último no se encontró ningún
ejemplo real con una biblioteca criptográfica (sin verificar).

MLS además pide cosas al servidor que hoy no existen: un directorio de
"KeyPackages" de un solo uso por dispositivo, y aceptar exactamente un commit
por grupo y época. Con un servidor central esto último es fácil. Lo difícil
está en el cliente: grupos que se "bifurcan" cuando dos clientes quedan en
estados distintos (problema documentado por
[Cryspen](https://pereq.eu/blog/mls-fork-resolution/) y por
[XMTP](https://improve.xmtp.org/t/xip-68-automated-fork-recovery/951)), y que
cada dispositivo es un miembro aparte que hay que añadir a cada grupo.

MLS es la mejor apuesta a futuro para los grupos de termchat. Hoy no hay una
pieza en Go en la que se pueda confiar. La etapa 2 deja un campo de versión en
el formato para poder cambiar después.

#### Diseño estático: llave por conversación envuelta a cada miembro

Es lo que hacían los equipos de [Keybase](https://book.keybase.io/docs/teams/crypto),
lo que hace [age](https://github.com/FiloSottile/age) con varios destinatarios,
y parecido a Delta Chat y a Session antes de su versión 2.

- Cada conversación tiene una llave simétrica aleatoria de 32 bytes.
- Esa llave se "envuelve" (cifra) para la llave pública de cada miembro con
  HPKE, y el servidor guarda una copia envuelta por miembro. El servidor nunca
  ve la llave en claro.
- Los mensajes se cifran con esa llave y los firma el remitente.
- Cuando alguien sale del grupo se genera una llave nueva (otra *época*) y se
  envuelve solo a los que quedan.

Lo que conserva: el servidor y quien robe su disco no leen el contenido; quien
sale deja de leer lo nuevo; los mensajes no se pueden falsificar entre miembros
(por la firma); el historial sigue disponible desde el servidor, cifrado.

Lo que cede:

- **Sin secreto hacia adelante.** Quien obtenga la llave privada de un usuario
  y además tenga los datos del servidor (un administrador malicioso, o alguien
  que robó ambos) descifra todo el historial de ese usuario. Rotar la llave de
  conversación cada cierto tiempo limita el daño por época, pero mientras el
  cliente guarde las llaves viejas para poder leer el historial, el beneficio
  es parcial. Es un intercambio directo: historial legible contra secreto
  hacia adelante.
- **Sin recuperación automática tras compromiso.** Solo al rotar, y la rotación
  la envuelve a la misma llave de usuario comprometida, así que en la práctica
  hace falta que el usuario cambie su identidad.
- **Sin negación plausible**: las firmas prueban quién escribió qué.

Para un chat cuyo modelo de amenaza es "no quiero que el administrador ni un
intruso en el servidor lean", es proporcional. Para alguien cuyo adversario
puede confiscar dispositivos, no alcanza, y hay que decirlo.

#### Noise

Noise es un marco para apretones de manos interactivos entre dos partes
conectadas a la vez (lo usa WireGuard). Sirve como transporte, y termchat ya
tiene TLS 1.3 para eso. No resuelve mensajes a alguien desconectado, ni grupos,
ni historial. [flynn/noise](https://github.com/flynn/noise) (BSD-3, v1.1.0 de
2024, con actividad sin etiquetar en diciembre de 2026) es la biblioteca usable
si algún día hiciera falta, por ejemplo para vincular dispositivos en vivo. No
se recomienda para esta ruta.

### 2.3 Qué cambia en el producto con cualquier E2E

Estas consecuencias son casi iguales para todos los diseños; lo que cambia es
cuánto cuesta cada una.

| Función | Hoy | Con E2E |
|---|---|---|
| Búsqueda | El servidor descifra y busca | El cliente busca sobre lo que ha descargado y descifrado. Necesita una caché local; mientras no exista, solo busca en lo cargado |
| Recorte de respuestas | El servidor lo genera al entregar y refleja ediciones | El cliente lo incluye cifrado al enviar, o lo resuelve desde su caché. Deja de reflejar ediciones posteriores salvo que el cliente tenga el original |
| Vista previa en la lista | `Conversation.Last` en claro | `Last` llega cifrado y el cliente lo descifra |
| Ediciones | El servidor reemplaza el texto | El autor envía un cifrado nuevo, firmado; el servidor solo comprueba autoría |
| Borrado, no leídos, marcas de lectura, silencio | Servidor | Sin cambio (son metadatos) |
| Limpieza de texto (controles, largo) | Servidor | **Pasa al cliente que recibe.** En una interfaz de terminal es un punto de seguridad: un mensaje malicioso con secuencias de escape no puede llegar crudo a la pantalla |
| Historial para quien entra después | Lo ve todo | Decisión de diseño: quien invita le envuelve las llaves de épocas pasadas (conserva lo actual) o no (más privado). Con Double Ratchet o MLS, por defecto no lo ve |
| Varias sesiones por usuario | Un token por sesión, cualquier máquina | Cada máquina necesita la llave privada: hay que vincular el dispositivo o usar la frase de recuperación |
| Restablecer contraseña por un administrador | Devuelve el acceso completo | Devuelve la cuenta, **no** las llaves. Sin frase de recuperación ni otro dispositivo, el historial cifrado se pierde y la identidad se reinicia |
| Archivos | El servidor los cifra en disco | El cliente los cifra por trozos antes de subir; nombre y llave del archivo viajan dentro del mensaje cifrado |
| Vista de imágenes | El cliente la dibuja tras descargar | Sin cambio, después de descifrar |
| Canales públicos (`general`) | Igual que todo | No pueden ser E2E de forma significativa (ver 1) |

### 2.4 Verificación de llaves en una terminal

El servidor reparte las llaves públicas, así que puede mentir y entregar una
suya. La defensa tiene tres niveles, en orden de costo:

1. **Confianza al primer uso**, igual que ya hace el cliente con el certificado
   del servidor en `internal/client/trust.go` (`known_servers`): la primera
   llave que se ve de un usuario se guarda; si cambia, aviso visible y el
   usuario decide. Es lo mínimo y casi no tiene costo de interfaz.
2. **Huella comparable**: mostrar un número corto por par de usuarios para
   compararlo en persona o por otro canal. El precedente es el número de
   seguridad de Signal: 60 dígitos en 12 grupos de 5, derivados de un hash
   iterado de las dos llaves de identidad, ordenados para que ambos vean lo
   mismo ([explicación](https://signal.org/blog/safety-number-updates/)). En una
   terminal se lee bien. `FormatFingerprint` ya agrupa en bloques.
3. **Marcar como verificado**: tras comparar, el contacto queda marcado y un
   cambio de llave pasa de aviso a bloqueo hasta volver a verificar.

No se recomienda transparencia de llaves (lo que Signal añadió en 2026 con
auditores externos): es desproporcionado para un servidor de aficionado.

### 2.5 Metadatos que el servidor sigue viendo

Con cualquier diseño de esta lista, el servidor sigue sabiendo: quién tiene
cuenta, quién habla con quién, a qué grupos pertenece cada uno y sus nombres,
cuándo y cuánto escribe cada quien, tamaño aproximado de mensajes y archivos,
direcciones IP, presencia, "escribiendo…", marcas de lectura, y a qué mensaje
responde otro si el identificador va en claro. El E2E protege el contenido, no
el grafo social. Reducir metadatos (como hace SimpleX o el remitente sellado de
Signal) es otro proyecto.

---

## 3. Pregunta 2: "libre", federación o P2P

### 3.1 Comparación

| Opción | Esfuerzo | Carga para el administrador | Spam y moderación | Relación con E2E |
|---|---|---|---|---|
| Un servidor por comunidad, fácil de montar, cliente multiservidor | Bajo | La de hoy | La de hoy: invitaciones y administradores | Independiente |
| Identidad portable (entrar a otro servidor con tu llave) | Medio | Baja: cada servidor sigue mandando en sus salas | Moderada: lista de servidores de origen permitidos | Se apoya en las llaves de la etapa 1 |
| Federación propia servidor a servidor | Alto | Media-alta: llaves de servidor, colas, compatibilidad entre versiones | Alta si es abierta; manejable con lista de permitidos | El servidor de origen responde por las llaves de sus usuarios |
| Hablar federación Matrix desde este servidor | Muy alto | Alta | Alta: es la red abierta | Habría que implementar Olm/Megolm |
| Ser un cliente de Matrix | Alto (se reescribe medio proyecto) | La de un homeserver Matrix | La de Matrix | Resuelto por mautrix-go, con `goolm` sin auditar |
| Relés tipo Nostr | Medio-alto | Baja por relé | Difícil en privados (remitentes de un solo uso) | NIP-17 sin secreto hacia adelante; Marmot (MLS) solo en Rust |
| libp2p con relés y buzones | Muy alto | Hay que operar relés y buzones igual | Sin autoridad central para moderar | Compatible, pero no ahorra nada |

#### Un servidor por comunidad, trivial de montar

Es lo que ya es termchat: un binario o un contenedor y una carpeta de datos.
"Libre" aquí significa que cualquiera monta el suyo y nadie depende de un
servidor ajeno. Lo que falta para que eso se sienta como una red es pequeño:
que el cliente pueda tener varias cuentas en varios servidores abiertas a la
vez, como se hace con IRC. El cliente ya guarda llaves y certificados por
servidor; lo que es único hoy es `session.json`.

Es el modelo de Signal llevado al extremo opuesto: Moxie Marlinspike defendió
en ["The ecosystem is moving"](https://signal.org/blog/the-ecosystem-is-moving/)
(2016) que federar congela el protocolo, porque ya no se puede cambiar sin
coordinar a todos los servidores. Para un proyecto de una persona que todavía
va a cambiar su protocolo de cifrado, ese argumento pesa. La
[respuesta de Matrix](https://matrix.org/blog/2020/01/02/on-privacy-versus-freedom/)
acepta el costo y sostiene que la libertad de correr tu servidor lo vale;
termchat ya da esa libertad sin federar.

#### Identidad portable y federación mínima propia

Los problemas duros de federar son conocidos: descubrir y rotar llaves de
servidor, ordenar eventos entre servidores, mantener coherente la membresía
cuando varios servidores escriben a la vez (la "resolución de estado" de
Matrix), rellenar historial que no se presenció, alojar medios ajenos, y el
abuso que llega por la puerta abierta.

Casi todos desaparecen con una regla: **cada conversación vive en un solo
servidor, que es su autoridad y pone el orden**. Así funcionan las salas de
XMPP, los grupos NIP-29 de Nostr e IRC. El precio es que la sala muere si
muere su servidor, cosa que ya pasa hoy.

Con esa regla hay dos niveles posibles:

- **Identidad portable** (propuesta propia de este informe, sin análisis de
  seguridad; el precedente más cercano es
  [polyproto](https://polyphony-chat.github.io/typespec-openapi/Protocol%20Specifications/core),
  donde el servidor de origen emite certificados de identidad que se presentan
  a servidores ajenos, y cuya madurez no se verificó): un usuario `ana@a.example` entra como
  invitada al servidor `b.example` demostrando que tiene la llave que
  `a.example` publica para ella. El cliente se conecta directo a `b.example`.
  No hay tráfico entre servidores más que una consulta de llaves. Es mucho
  menos que federar y cubre "hablar con gente de otro servidor" si el cliente
  ya es multiservidor.
- **Federación por lista de permitidos**: los administradores de dos servidores
  se emparejan a mano (como los "Connected Workspaces" de
  [Mattermost](https://docs.mattermost.com/administration-guide/onboard/connected-workspaces.html)),
  y los servidores se reenvían eventos firmados. Sirve para que el usuario
  reciba mensajes sin conectarse al otro servidor. Requiere llaves de servidor,
  firmas por petición, colas de reintento y cuidar compatibilidad entre
  versiones. El diseño de llaves de servidor de Matrix
  ([especificación](https://spec.matrix.org/latest/server-server-api/)) es la
  plantilla mejor documentada.

#### Matrix

La especificación va en la v1.20 (2026-12-17) y las salas en la versión 12,
que salió de una corrección coordinada de seguridad en 2025
([Project Hydra](https://matrix.org/blog/2025/08/project-hydra-improving-state-res/))
tras diez años de producción.

- **Implementar la federación en este servidor**: firmar eventos y descubrir
  servidores es mecánico; las reglas de autorización por versión de sala y la
  resolución de estado no lo son. Dendrite, el servidor en Go de la propia
  Element, está en modo de mantenimiento. No se encontró ninguna implementación
  mínima creíble que federe. Descartado.
- **Convertir termchat en cliente de Matrix**: es viable técnicamente.
  [mautrix-go](https://github.com/mautrix/go) v0.34.0 (MPL-2.0) es Go puro por
  defecto desde diciembre de 2026 y trae E2E con verificación cruzada y respaldo
  de llaves. Pero se tira el servidor propio, el protocolo y buena parte del
  cliente, y se hereda la operación de un homeserver (Synapse es AGPL y pesado;
  Continuwuity y Tuwunel son las alternativas ligeras vivas) con sus problemas
  de la red abierta: oleadas de invitaciones basura y la caché de medios
  remotos, que puede dejar al administrador alojando contenido ilegal que
  ningún usuario suyo publicó. Ya existe [gomuks](https://github.com/gomuks/gomuks)
  como cliente de terminal. Es otro proyecto, no una etapa de este.

#### Nostr

Identidades que son llaves, relés tontos que guardan y reparten eventos
firmados. Lo relevante:

- Mensajes privados ([NIP-17](https://github.com/nostr-protocol/nips/blob/master/17.md)):
  el relé no ve remitente ni contenido, pero sí destinatario. Sin secreto hacia
  adelante por diseño, y no recomendado para grupos de más de unos diez.
- Grupos ([NIP-29](https://github.com/nostr-protocol/nips/blob/master/29.md)):
  el relé es la autoridad del grupo y no hay cifrado. Es casi el modelo de
  termchat con otro formato.
- [Marmot](https://github.com/marmot-protocol/marmot): MLS sobre Nostr, con
  auditorías de Least Authority en 2025-2026. Solo existe en Rust.
- Biblioteca de Go: `go-nostr` fue archivada el 2026-01-24 a favor de
  [`fiatjaf.com/nostr`](https://pkg.go.dev/fiatjaf.com/nostr), que no tiene
  versiones etiquetadas.

Adoptarlo significa cambiar identidades (secp256k1), formato y modelo de
permisos, para obtener una red donde el E2E bueno no está disponible en Go.
No compensa.

#### libp2p / P2P

[go-libp2p](https://github.com/libp2p/go-libp2p) (MIT, v0.55.0 del 2026-12-21)
está muy vivo, pero:

- La perforación de NAT funciona alrededor del 70 % de las veces en la
  [medición más grande publicada](https://arxiv.org/abs/2510.27500); el resto
  necesita un relé. Los relés públicos limitan a 2 minutos y 128 KB por
  conexión, así que hay que operar los propios.
- No resuelve mensajes a desconectados. Todos los proyectos que lo usan para
  chat (Berty, Waku, Quiet) acaban añadiendo nodos siempre encendidos.
- Sin servidor no hay cuentas, ni administradores, ni moderación como la
  actual.

Se termina operando servidores igual, con más complejidad. El documento de
diseño ya lo había descartado por estas razones y la investigación lo confirma.

#### Otros que vale la pena conocer

- **XMPP**: la federación abierta más madura. Su cifrado (OMEMO) sigue marcado
  como experimental. Hacer que este servidor hable XMPP equivale a reescribir
  Prosody. Si el objetivo fuera interoperar, lo sensato sería usar Prosody.
- **[SimpleX](https://github.com/simplex-chat/simplex-chat)**: sin
  identificadores de usuario, relés autoalojables, Double Ratchet con
  intercambio poscuántico, auditado tres veces por Trail of Bits. Es el mejor
  ejemplo de minimizar metadatos. AGPL y Haskell; sirve de inspiración, no de
  dependencia.
- **Delta Chat**: usa el correo como federación. Recorrido instructivo: un
  análisis de ETH Zurich encontró fallos en 2024, se corrigieron, y aún no
  tiene secreto hacia adelante.

### 3.2 Aspecto legal, breve

Abrir el registro o federar cambia la posición legal del administrador. La Ley
de Seguridad en Línea del Reino Unido aplica a cualquier servicio entre
usuarios con usuarios británicos, sin importar tamaño ni país; varios foros e
instancias pequeñas cerraron o bloquearon al Reino Unido en 2025 citándola. La
DSA europea exime a las microempresas solo de una parte. Un servidor cerrado,
por invitación, sin salas públicas y sin caché de medios ajenos queda fuera de
casi toda esa carga. Es un argumento más para no abrir la federación. Esto no
es asesoría legal.

---

## 4. Boceto concreto por etapa

Bibliotecas para las etapas 1 a 3 (ninguna nueva salvo que se indique):

| Paquete | Versión | Licencia | Uso |
|---|---|---|---|
| `crypto/hpke` | biblioteca estándar, desde Go 1.26 | BSD-3 | envolver llaves; KEM `MLKEM768X25519()` (híbrido) o `DHKEM(ecdh.X25519())` |
| `crypto/ed25519`, `crypto/ecdh`, `crypto/mlkem`, `crypto/hkdf`, `crypto/rand` | biblioteca estándar (Go 1.27) | BSD-3 | firmas, llaves, derivación |
| `golang.org/x/crypto` (`chacha20poly1305`, `argon2`) | v0.62.0, ya en `go.mod` | BSD-3 | cifrado de mensajes y archivos, respaldo de llaves |
| `filippo.io/age` | v1.4.0 (2026-12-01) | BSD-3 | **opcional**: referencia del patrón, o para el cifrado de archivos por trozos si no se quiere escribirlo |

`crypto/hpke` solo ofrece el modo base, sin autenticar al remitente; por eso
todo lo que se envuelve va además firmado con Ed25519.

### Etapa 1: identidad, directorio y verificación

Decisión de fondo (ver 6.1): **una identidad por usuario, copiada a sus
dispositivos**, en lugar de llaves por dispositivo. Los remitentes envuelven
una vez por miembro y no dependen de una lista de dispositivos que el servidor
podría alterar, que fue justo la debilidad de Matrix.

Identidad de usuario, generada en el cliente:

- par Ed25519 para firmar;
- par HPKE para recibir llaves envueltas;
- la pública HPKE va firmada por la Ed25519;
- huella = SHA-256 de la pública Ed25519.

La llave X25519 actual no se reutiliza; la columna `users.pubkey` queda como
legado.

Frase de recuperación: 160 bits aleatorios mostrados una sola vez en grupos,
con el mismo estilo que `newInviteCode`. De ella se deriva (Argon2id + HKDF) la
llave que cifra un respaldo de la identidad y del llavero de conversaciones; el
servidor guarda ese respaldo sin poder abrirlo. Un dispositivo nuevo pide la
frase tras iniciar sesión.

Cambios:

- `internal/proto/proto.go`: `RegisterReq` gana `Identity` (públicas y firma);
  comandos nuevos `CmdPutIdentity`, `CmdIdentities` (pedir llaves de usuarios),
  `CmdPutBackup`, `CmdGetBackup`; evento `EvIdentity` cuando alguien cambia su
  llave; `User` gana la huella. Añadir un número de versión de protocolo en
  `EvReady`, que hoy no existe.
- `internal/server/migrate.go` (esquema v3): tabla `identities(user_id,
  sign_pub, kem_pub, sig, created, replaced_at)` y `key_backups(user_id, blob,
  updated)`.
- `internal/server/http.go`, `commands.go`: guardar y servir lo anterior. El
  servidor verifica la firma al recibir, pero los clientes no confían en eso.
- `internal/client/`: paquete nuevo `e2e` (generación, llavero en disco con
  0600, respaldo). `trust.go` gana `known_users` con el mismo formato y reglas
  que `known_servers`.
- `internal/ui/`: diálogo de frase de recuperación al registrarse, pantalla de
  huella por contacto, aviso de cambio de llave, marca de verificado.
- `README.md` y `admin reset-password`: explicar que restablecer la contraseña
  no recupera llaves.

### Etapa 2: mensajes directos

- Al abrir un directo, el cliente que lo crea genera la llave de la
  conversación (época 1) y la envuelve con HPKE a las dos identidades. La
  información de contexto de HPKE incluye conversación, época y huellas.
- Mensaje: JSON con texto, respuesta (identificador y recorte) y, si aplica,
  datos del archivo; se rellena a tamaños escalonados; se cifra con
  XChaCha20-Poly1305 con una llave derivada de la de época; los datos
  asociados atan conversación, época, remitente y un identificador aleatorio
  generado por el cliente (el del servidor no se conoce al cifrar). Todo va
  firmado con la Ed25519 del remitente.
- Un byte de versión de formato al inicio, para poder sustituir el esquema.

Cambios:

- `proto.go`: `SendData`, `EditData` y `Message` ganan `Enc` (época, cifrado,
  firma, identificador del cliente) como alternativa a `Text`;
  `Conversation` gana `E2E bool` y época actual; comandos `CmdConvKeys` /
  `EvConvKeys` para subir y bajar llaves envueltas.
- Archivos: hoy `POST /api/files` crea el mensaje en el servidor. Pasa a dos
  pasos: subir el blob ya cifrado (devuelve un identificador) y luego `CmdSend`
  con el mensaje cifrado que lo referencia. El cliente cifra por trozos de
  64 KiB con una llave aleatoria por archivo; nombre, tamaño real, llave y hash
  van dentro del mensaje.
- Esquema: `conv_keys(conv_id, epoch, user_id, wrapped, wrapped_by, sig)`;
  `messages` gana `epoch` y `client_id`; `convs` gana `e2e`.
- `internal/server/store.go`, `messages.go`: en conversaciones E2E no generar
  `replySnippet`, no incluirlas en `cmdSearch`, no limpiar texto. La llave
  maestra sigue cifrando en disco como segunda capa.
- `internal/client/e2e`: cifrar, descifrar, verificar firma, **limpiar el
  texto recibido** antes de pasarlo a la interfaz.
- `internal/ui`: indicador de candado por conversación; estado "no se pudo
  descifrar" por mensaje.
- Directos existentes: se quedan como están, marcados como no E2E, y los
  nuevos mensajes pasan a E2E cuando ambos tienen identidad. No se recifra el
  historial viejo.

### Etapa 3: grupos privados y lo que se muda al cliente

- Misma mecánica con N miembros. Rotación obligatoria de época cuando alguien
  sale o es expulsado, y cuando un miembro cambia su identidad; rotación
  periódica opcional.
- **Membresía firmada**: cada alta, baja y cambio de administrador es un evento
  firmado por quien lo hace y encadenado por hash al anterior. Los clientes
  solo envuelven llaves a quien fue añadido por un evento válido, y muestran
  los cambios. Sin esto, el servidor podría añadir un miembro fantasma.
- Al invitar, quien invita envuelve al nuevo las épocas que tiene (política por
  defecto propuesta, ver 6.3).
- Tabla `member_events(conv_id, seq, actor, action, target, prev_hash, sig)`.
  `CmdInvite`, `CmdKick`, `CmdLeave`, `CmdSetGroupAdmin` y `CmdCreate` llevan
  el evento firmado.
- Búsqueda: caché local cifrada de mensajes descifrados y búsqueda sobre ella.
  `modernc.org/sqlite` ya está en el módulo para el servidor; usarlo en el
  cliente aumenta su binario. Alternativa inicial: buscar solo en lo cargado y
  avisarlo.
- Canales (`KindChannel`): sin cambio, etiquetados como no E2E en la interfaz.

### Etapa 4: cliente multiservidor

- `internal/client/config.go`: `Session` pasa a ser una lista; un `Client` por
  servidor.
- `internal/ui`: selector de servidor, no leídos y campana por servidor.
- Ningún cambio en el servidor ni en el protocolo.

### Etapa 5 (condicional): identidad portable o federación mínima

Solo si existen al menos dos comunidades reales que lo pidan.

- Llave Ed25519 de servidor publicada en una ruta conocida bajo HTTPS, junto
  con el directorio de identidades de sus usuarios.
- Tabla `peers` con servidores permitidos, añadida a mano por el administrador.
- Usuarios remotos como filas de `users` con dominio de origen; entran con un
  reto firmado por su identidad en lugar de contraseña.
- Las salas siguen perteneciendo a un solo servidor.
- El paso siguiente, reenvío de eventos entre servidores, no se detalla aquí:
  conviene diseñarlo cuando haya un caso de uso concreto.

Con las etapas 1 a 3 hechas, federar es más seguro: los servidores ajenos solo
transportan cifrado, y las huellas ya no dependen de ningún servidor.

---

## 5. Lo que significa que no esté auditado

- Las primitivas (HPKE sobre X25519 y ML-KEM, Ed25519, ChaCha20-Poly1305) son
  estándar y las de la biblioteca de Go fueron revisadas por Trail of Bits en
  2025. El paquete `crypto/hpke` es posterior a esa auditoría.
- El **protocolo** que las combina sería propio: formato de mensajes, manejo de
  épocas, membresía firmada, respaldo, verificación. Ahí es donde fallan los
  sistemas reales. Matrix tuvo fallos explotables durante años con equipo
  dedicado; OpenMLS tuvo un hallazgo alto en 2026; Delta Chat los tuvo en 2024.
- Se puede decir a los usuarios: "los mensajes directos y de grupos privados
  se cifran en tu equipo; el servidor guarda datos que no puede leer por
  diseño; el diseño es público y no ha sido auditado".
- No se debe decir: "seguro como Signal", "cifrado de grado militar",
  "imposible de leer", ni recomendarlo a quien arriesgue su seguridad física o
  legal. La advertencia actual del README debe mantenerse, ajustada.
- Lo que reduce el riesgo sin auditoría: mantener el diseño pequeño, publicar
  una especificación corta del formato, pruebas con vectores fijos, pruebas de
  un servidor malicioso (que entregue llaves falsas, repita, reordene u omita
  mensajes, añada miembros), y pedir revisión pública antes de anunciarlo.

---

## 6. Riesgos y decisiones abiertas

### 6.1 Decisiones que le tocan al dueño

1. **Identidad por usuario o por dispositivo.** Por usuario (recomendado) es
   mucho más simple y evita confiar en listas de dispositivos; a cambio, perder
   un dispositivo obliga a reiniciar la identidad y los contactos ven un aviso.
   Por dispositivo permite revocar uno solo, y cuesta bastante más.
2. **Híbrido poscuántico o X25519 solo.** `MLKEM768X25519()` protege contra
   "guardar ahora, descifrar después" y viene en la biblioteca estándar; cada
   llave envuelta ocupa alrededor de 1,1 KB más. Recomendación: híbrido.
3. **Historial para quien entra después a un grupo.** Verlo (como hoy) o no.
4. **Qué pasa con `general` y los canales.** Recomendación: no E2E, con
   etiqueta. Alternativa: eliminar los canales públicos.
5. **Qué pasa con el historial existente.** Recomendación: dejarlo con cifrado
   de servidor y marcado; no recifrar.
6. **Recuperación.** ¿Se acepta que quien pierda la frase y todos sus
   dispositivos pierda su historial? Es la consecuencia directa de que el
   administrador no pueda leer.
7. **Búsqueda.** ¿Vale una caché local en el cliente, con lo que implica
   (datos descifrados en disco del usuario, binario más grande)?
8. **Negación plausible.** Las firmas la eliminan. Para este uso parece
   aceptable.
9. **Licencia del proyecto.** No hay archivo de licencia en el repositorio.
   Importa para "libre" y para qué dependencias se pueden usar (GPL y AGPL
   quedarían excluidas con una licencia permisiva).
10. **Qué significa "libre" en concreto.** Si la meta es hablar con la red
    Matrix existente, la respuesta es otro proyecto (cliente Matrix). Si es que
    nadie dependa de un servidor ajeno, la etapa 4 ya lo cumple.

### 6.2 Riesgos técnicos

- **El servidor sigue pudiendo** omitir, retrasar, reordenar o repetir
  mensajes, y negar el servicio. Contadores por remitente detectan parte.
- **Compromiso de un dispositivo** expone todo el historial del usuario
  mientras la llave siga siendo la misma. Es la limitación central del diseño.
- **Secuencias de escape en la terminal**: al quitar la limpieza del servidor,
  un fallo en la del cliente se convierte en ejecución de secuencias en la
  pantalla de la víctima.
- **Clientes viejos y nuevos mezclados** durante la transición: hace falta
  versión de protocolo y un comportamiento claro ("actualiza para leer esto").
- **Cambio de protocolo irreversible para los datos**: lo cifrado con el
  formato 1 habrá que seguir pudiendo leerlo siempre.
- **Dependencia de una API reciente**: `crypto/hpke` existe desde Go 1.26; el
  borrador en que se basa la variante híbrida (`draft-ietf-hpke-pq`) aún no es
  RFC, y no se verificó si su formato puede cambiar.
- **Carga de mantenimiento**: las etapas 1 a 3 tocan protocolo, servidor,
  cliente e interfaz a la vez. Conviene que cada etapa sea publicable sola.

---

## 7. Lo que no se pudo verificar

- Que exista una auditoría externa del código de libsignal, de `goolm`, de
  `flynn/noise`, de `cloudflare/circl`, de `filippo.io/age` o de mls-rs. No se
  encontró ninguna; la ausencia no está probada.
- Que `go.mau.fi/libsignal` carezca de PQXDH en el código (solo se revisaron el
  README y los títulos de commits).
- Que `goolm` sea usable de forma estable fuera de Matrix, y si comparte los
  fallos señalados en vodozemac en febrero de 2026. La entrada de Soatok sobre
  vodozemac no se abrió directamente; se leyó la respuesta de Matrix.
- Las afirmaciones de conformidad e interoperabilidad de `thomas-vilte/mls-go`
  y `tmc/mls` (son declaraciones de sus autores).
- Que exista algún enlace para Go de OpenMLS, mls-rs, core-crypto o Marmot, o
  algún ejemplo de biblioteca criptográfica en Rust ejecutada desde Go con
  wazero. No se encontraron.
- Los informes en PDF de SRLabs (OpenMLS) y Least Authority (Marmot) no se
  abrieron; los datos vienen de las entradas que los anuncian.
- El estado general del despliegue de RCS cifrado entre Apple y Google, y qué
  biblioteca de MLS usan Google, Apple y Discord.
- Si el KEM `MLKEM768X25519` es idéntico byte a byte a X-Wing, y si su formato
  es definitivo.
- Que alguna auditoría posterior a 2025 cubra `crypto/hpke`, y la versión
  exacta en que entró `crypto/mlkem` (se cree Go 1.24).
- El conteo exacto de iteraciones del número de seguridad de Signal y los
  detalles de bits de la verificación SAS de Matrix.
- Consumo de memoria de un homeserver Matrix pequeño en salas grandes (solo
  anécdotas); si gomuks y gomatrixserverlib requieren cgo.
- Si el núcleo de `fiatjaf.com/nostr` es Go puro; la eficacia real de las
  medidas contra spam en Nostr.
- El impacto de go-libp2p en el tamaño del binario.
- Licencia y versión exacta de ejabberd; qué proporción de clientes XMPP usa el
  OMEMO antiguo.
- Si Session publicó ya su protocolo v2; versión actual de SimpleX; estado de
  Autocrypt v2 en Delta Chat.
- El contenido del documento de Ofcom sobre servicios federados (el PDF
  devolvió 403), las cifras de multas de la ley británica, y cómo trata la DSA
  a un chat privado y cifrado.
- La propuesta de "identidad portable" de la sección 3 es de este informe y no
  se ha analizado su seguridad; la madurez de polyproto, su precedente más
  cercano, no se verificó.
- Los esfuerzos ("bajo", "medio", "alto") son estimaciones cualitativas.

---

## 8. Fuentes

Signal

- libsignal: https://github.com/signalapp/libsignal
- PQXDH: https://signal.org/docs/specifications/pqxdh/
- SPQR / Triple Ratchet: https://signal.org/blog/spqr/
- Números de seguridad: https://signal.org/blog/safety-number-updates/
- Verificación automática de llaves: https://signal.org/blog/automatic-key-verification/
- "The ecosystem is moving": https://signal.org/blog/the-ecosystem-is-moving/
- go.mau.fi/libsignal: https://github.com/tulir/libsignal-protocol-go
- libsignalgo: https://github.com/mautrix/signal/tree/main/pkg/libsignalgo
- status-im/doubleratchet: https://github.com/status-im/doubleratchet

Olm/Megolm y Matrix

- vodozemac: https://github.com/matrix-org/vodozemac
- Auditoría de vodozemac: https://leastauthority.com/static/publications/LeastAuthority-Matrix_vodozemac_Final_Audit_Report.pdf
- Vulnerabilidades de 2022: https://nebuchadnezzar-megolm.github.io/
- Fallos de libolm: https://soatok.blog/2024/08/14/security-issues-in-matrixs-olm-library/
- Respuesta de Matrix sobre vodozemac (2026): https://matrix.org/blog/2026/02/analysis-of-reported-issues-in-vodozemac/
- mautrix-go: https://github.com/mautrix/go · registro de cambios: https://github.com/mautrix/go/blob/main/CHANGELOG.md
- Especificación: https://spec.matrix.org/latest/ · servidor a servidor: https://spec.matrix.org/latest/server-server-api/
- Project Hydra: https://matrix.org/blog/2025/08/project-hydra-improving-state-res/
- Resolución de estado 2.1: https://matrix.org/docs/spec-guides/state-res-2.1/
- Servidores: https://matrix.org/ecosystem/servers/ · Dendrite: https://github.com/element-hq/dendrite
- Policy servers: https://matrix.org/blog/2025/04/introducing-policy-servers/
- "On privacy versus freedom": https://matrix.org/blog/2020/01/02/on-privacy-versus-freedom/
- gomuks: https://github.com/gomuks/gomuks

MLS

- RFC 9420: https://www.rfc-editor.org/rfc/rfc9420.html · RFC 9750: https://www.rfc-editor.org/rfc/rfc9750.html
- Documentos del grupo: https://datatracker.ietf.org/wg/mls/documents/
- emersion/go-mls: https://github.com/emersion/go-mls
- thomas-vilte/mls-go: https://github.com/thomas-vilte/mls-go
- tmc/mls: https://github.com/tmc/mls
- OpenMLS: https://github.com/openmls/openmls · auditoría: https://blog.openmls.tech/posts/2026-05-27-independent-audit/
- mls-rs: https://github.com/awslabs/mls-rs
- Bifurcaciones: https://pereq.eu/blog/mls-fork-resolution/ · https://improve.xmtp.org/t/xip-68-automated-fork-recovery/951
- MLS en Matrix: https://arewemlsyet.com/
- Rust desde Go con wazero: https://arcjet.com/blog/webassembly-on-the-server-compiling-rust-to-wasm-and-executing-it-from-go

Piezas de Go

- crypto/hpke: https://pkg.go.dev/crypto/hpke · notas de Go 1.26: https://go.dev/doc/go1.26
- crypto/mlkem: https://pkg.go.dev/crypto/mlkem
- Auditoría de Trail of Bits: https://go.dev/blog/tob-crypto-audit
- age: https://github.com/FiloSottile/age · https://pkg.go.dev/filippo.io/age
- nacl/box: https://pkg.go.dev/golang.org/x/crypto/nacl/box
- circl: https://github.com/cloudflare/circl
- flynn/noise: https://github.com/flynn/noise

Diseños estáticos de referencia

- Keybase: https://book.keybase.io/docs/chat/crypto · https://book.keybase.io/docs/teams/crypto
- Session: https://getsession.org/blog/session-protocol-explained
- Delta Chat: https://delta.chat/en/help · análisis de ETH: https://eprint.iacr.org/2024/918

Federación, relés y P2P

- NIP-17: https://github.com/nostr-protocol/nips/blob/master/17.md
- NIP-29: https://github.com/nostr-protocol/nips/blob/master/29.md
- NIP-44: https://github.com/nostr-protocol/nips/blob/master/44.md
- Marmot: https://github.com/marmot-protocol/marmot
- nostrlib: https://pkg.go.dev/fiatjaf.com/nostr
- go-libp2p: https://github.com/libp2p/go-libp2p
- Medición de DCUtR: https://arxiv.org/abs/2510.27500
- Límites de relés: https://pkg.go.dev/github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/relay
- Berty: https://github.com/berty/berty · Quiet: https://github.com/TryQuiet/quiet
- OMEMO: https://xmpp.org/extensions/xep-0384.html · mellium: https://codeberg.org/mellium/xmpp
- SimpleX: https://github.com/simplex-chat/simplex-chat
- Mattermost Connected Workspaces: https://docs.mattermost.com/administration-guide/onboard/connected-workspaces.html

Legal y abuso

- Guía de IFTAS sobre la ley británica: https://about.iftas.org/2025/07/30/navigating-the-uk-online-safety-act/
- Bloqueos por la ley británica: https://blocked.org.uk/osa-blocks
- Postura de matrix.org (2026): https://matrix.org/blog/2026/02/welcome-discord/
- Incidente de spam en Ubuntu: https://discourse.ubuntu.com/t/advisory-spam-invite-incident-2024-09-13/48034
- DSA, artículo 19: https://www.springlex.eu/en/packages/dsa/dsa-regulation/article-19/

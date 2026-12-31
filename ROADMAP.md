# Roadmap: orquestación básica, estable y ligera

## Objetivo y alcance

Construir una alternativa ligera a Kubernetes para entornos pequeños y medianos,
con servidores de recursos limitados y equipos de operación reducidos. Debe
ofrecer las funciones esenciales de orquestación —estado deseado, réplicas,
recuperación, actualizaciones, descubrimiento y exposición de servicios,
almacenamiento y operación básica— con menor consumo de RAM y complejidad
operativa. La estabilidad y la protección de los datos prevalecen sobre añadir
funciones o reducir recursos a costa de la fiabilidad.
**No se busca compatibilidad con la API de Kubernetes**, manifiestos Kubernetes,
`kubectl` ni paridad de funcionalidades.

El primer objetivo es Linux, Docker, un control plane con SQLite y de uno a
varios agentes, incluidos despliegues en los que compartan servidor para ahorrar
recursos. El control plane único es un punto de fallo; su recuperación no
equivale a alta disponibilidad. El almacenamiento distribuido con GlusterFS
forma parte del objetivo para las cargas con volúmenes persistentes; las cargas
sin volúmenes no deben requerirlo. Las cargas con estado requieren también una
política explícita de almacenamiento y exclusión. Evitar etcd y servicios
adicionales innecesarios. Malla, proxy, construcción desde fuente, HPA, Jobs y
CronJobs deben seguir siendo opcionales para las cargas que no los necesiten;
documentar las dependencias concretas del perfil distribuido.

El ahorro frente a Kubernetes es un objetivo por demostrar, no un resultado ya
medido. Los límites de nodos, cargas y RAM soportados se establecerán con
pruebas reproducibles, sin prometer cifras hasta disponer de mediciones.

## Punto de partida

Ya existen piezas de reconciliación, planificación de réplicas, sondeos,
actualizaciones, SQLite, red opcional, rutas, Jobs y autoescalado. La integración
de GlusterFS permite usar un volumen previamente aprovisionado, montar una
fuente configurada al iniciar el agente y comprobar el tipo de montaje antes de
preparar volúmenes; también existen utilidades para firewall y configuración de
quórum de un conjunto de tres réplicas completas. Esto no equivale a
aprovisionamiento automático ni verifica por sí solo la salud de los datos.
Su existencia no implica que estén validadas para producción. En particular, el self-fencing
es de mejor esfuerzo y puede haber réplicas duplicadas en una partición; DNS y
proxy tienen límites de disponibilidad, y no hay rollback de despliegues.
Los puntos siguientes están pendientes de implementar **o validar y endurecer**
según corresponda; no se deben dar por completos solo por existir código.

## P0 — Definir y verificar el núcleo

- [ ] Precisar el perfil mínimo soportado: versiones de Linux y Docker,
  arquitecturas, dependencias, configuración y límites operativos. Documentar
  claramente qué componentes son opcionales y qué ocurre si faltan.
- [ ] Definir escenarios representativos de uno y varios servidores pequeños
  o medianos, con y sin almacenamiento distribuido. Medir pronto la RAM total
  de la plataforma y establecer presupuestos por escenario antes de ampliar
  funcionalidades.
- [ ] Automatizar una prueba de extremo a extremo con un daemon Docker dedicado:
  crear una aplicación desde una imagen, alcanzar las réplicas deseadas,
  comprobar salud, actualizarla, reducirla y eliminarla sin dejar recursos
  gestionados huérfanos. Verificar el estado observado, no solo la respuesta API.
- [ ] Probar con dos agentes y Docker dedicados la distribución de réplicas,
  falta de capacidad, caída y reconexión de un nodo, y reinicio del control plane.
  Registrar los resultados y hacer explícitas las fases omitidas.
- [ ] Mantener pruebas automáticas de regresión para reconciliación, scheduler,
  persistencia y rutas, incluyendo errores y reintentos; ejecutarlas en CI.

**Criterio de salida:** las pruebas del núcleo pasan repetidamente en un entorno
limpio, con pasos reproducibles y sin requerir HPA, compilación ni proxy.

## P1 — Recuperación y actualizaciones seguras

- [X] Validar idempotencia y recuperación tras reinicios del agente, Docker y
  control plane, incluidos cambios interrumpidos y errores temporales. Acotar
  concurrencia, tiempos de espera y backoff; exponer errores persistentes.
- [ ] Separar y documentar preparación para recibir tráfico y recuperación de
  procesos: evitar enviar tráfico antes de estar listo o reiniciar aplicaciones
  solo por un arranque lento. Definir tiempos y umbrales configurables y seguros.
- [ ] Completar el ciclo de despliegue: progreso y fallo observables, plazo
  límite, conservación de la revisión anterior y rollback explícito probado.
  Identificar la imagen por digest para que un tag mutable no cambie el rollout.
- [ ] Probar que una actualización fallida conserva o restaura el servicio
  anterior y que el proxy confirma la transición antes de retirar backends,
  cuando exista ruta. Documentar los límites del drenaje y de las conexiones.
- [ ] Definir el comportamiento ante particiones y pérdida del control plane:
  mantener la opción conservadora, mostrar nodos y réplicas inciertos y no
  prometer exclusión estricta con el self-fencing actual.

**Criterio de salida:** las pruebas de fallo y reinicio recuperan el estado
deseado sin intervención salvo en casos inciertos, que quedan visibles y con
procedimiento manual documentado.

## P2 — Servicios y almacenamiento distribuido

- [ ] Validar conectividad y descubrimiento entre nodos, retirada de endpoints
  no sanos y recuperación tras perder y restaurar la malla. Documentar TTL,
  cachés y que DNS por sí solo no garantiza balanceo ni conexiones sin cortes.
- [ ] Validar publicación HTTP/HTTPS con un proxy opcional, errores de
  configuración y recuperación del proxy. Mantener servicios internos sin
  necesidad de exponerlos públicamente.
- [ ] Definir el perfil soportado de GlusterFS: topología, versiones,
  requisitos de red, discos, quórum y capacidad; documentar qué configura el
  administrador y qué gestiona Vira. Partir del conjunto de tres réplicas
  completas en nodos distintos que valida la utilidad actual, sin presentarlo
  como requisito de todas las instalaciones de GlusterFS.
- [ ] Completar y validar el ciclo de vida de los volúmenes compartidos:
  aprovisionamiento inicial documentado, montaje y reconexión en cada nodo,
  persistencia al reprogramar, políticas de retención y eliminación explícita.
  Evitar escrituras locales accidentales si falta el montaje y comprobar la
  identidad y disponibilidad del volumen, no solo el tipo de filesystem.
- [ ] Exponer al operador estado y errores del montaje y almacenamiento,
  capacidad disponible, pérdida de quórum y recuperación; impedir nuevas
  asignaciones con volúmenes cuando no se cumplan las condiciones definidas.
- [ ] Probar con tres nodos de almacenamiento y datos reales la pérdida y
  recuperación de un nodo, una partición, falta de quórum y resincronización.
  Detectar y documentar el tratamiento manual de conflictos o split-brain;
  no afirmar recuperación automática hasta comprobarla.
- [ ] Documentar y ensayar copias independientes y restauración de los datos
  compartidos, incluyendo consistencia de aplicación y pérdida del volumen.
  La replicación no sustituye a una copia de seguridad.
- [ ] Para un volumen de un solo escritor, impedir la reasignación automática
  ante una partición mientras no exista exclusión verificable; requerir
  intervención o fencing externo. No considerar GlusterFS ni self-fencing
  suficientes por sí solos para garantizar un único escritor.

**Criterio de salida:** una app sin estado se comunica entre nodos y se publica
opcionalmente; una app con volumen distribuido conserva sus datos tras reinicios
y el fallo de un nodo en la topología soportada. Las particiones, los límites
de escritor único y la restauración desde copia están probados y documentados.

## P3 — Operación y seguridad básicas

- [ ] Exponer estado y causas accionables para nodos, réplicas, despliegues y
  capacidad insuficiente; añadir consulta de logs con límites de acceso y
  consumo, sin prometer almacenamiento centralizado.
- [ ] Documentar y probar copias consistentes y restauración de SQLite junto
  con las claves e identidades necesarias; verificar el arranque y la recuperación
  en una instalación limpia sin exponer secretos.
- [ ] Endurecer el perfil recomendado: TLS y credenciales individuales para
  agentes remotos, acceso administrativo restringido, permisos mínimos y
  procedimiento de rotación y revocación. Documentar y probar la renovación de
  certificados antes de su caducidad.
- [ ] Documentar instalación, actualización y vuelta atrás de binarios y
  migraciones de datos, con requisitos de compatibilidad entre control plane y
  agentes. Probar actualización y restauración desde una versión anterior.
- [ ] Acotar y limpiar revisiones, eventos, logs y recursos históricos sin
  borrar datos necesarios para rollback o recuperación.

**Criterio de salida:** un operador puede detectar un fallo, consultar su causa
y recuperar una copia siguiendo la documentación, sin perder las claves.

## P4 — Ligereza y funcionalidades opcionales

- [ ] Medir RSS, CPU, disco y tiempo de arranque del control plane y del agente
  en reposo y bajo carga, indicando hardware, número de nodos y réplicas.
  Establecer presupuestos a partir de esa línea base y detectar regresiones en CI.
- [ ] Comparar el consumo total de la plataforma con una distribución ligera
  de Kubernetes, como K3s, en el mismo hardware o máquinas virtuales y con
  cargas y funciones equivalentes. Registrar versiones, configuración y método,
  distinguir memoria de aplicaciones y plataforma, e incluir Docker y servicios
  auxiliares en cada escenario. Publicar las diferencias funcionales para no
  presentar la comparación como equivalencia completa.
- [ ] Medir por separado CPU, memoria, disco y red del perfil con GlusterFS,
  incluyendo el coste de replicación y recuperación; documentar sus requisitos
  mínimos sin imponerlos a las cargas sin volúmenes distribuidos.
- [ ] Reducir sondeos, retención y consumo solo cuando las mediciones lo
  justifiquen, conservando las garantías y pruebas anteriores.
- [ ] Validar por separado HPA, Jobs, CronJobs y construcción desde fuente,
  incluyendo límites de recursos y fallos; no bloquear el perfil mínimo por
  estas funciones. Posponer HA del control plane y API compatible con Kubernetes
  hasta tener una necesidad y un diseño específicos.

**Criterio de salida:** existen una línea base y una comparación reproducibles,
presupuestos de recursos documentados para los escenarios soportados y ninguna
dependencia opcional es imprescindible para el núcleo. Si no se alcanza un
menor consumo de RAM en un escenario comparable, investigar antes de afirmar
esa ventaja.

## Referencia histórica y operativa

Lo que sigue conserva notas de implementación y uso anteriores. Algunas pueden
estar desactualizadas o describir componentes que ya no están activos; no son
un indicador de validación ni sustituyen el plan anterior. Para el entorno
local, consultar también [docs/desarrollo-local.md](docs/desarrollo-local.md).

---

# Historial: implementación de `worker-agent` en Go

Este documento detalla los pasos para construir el agente de nodo (`cmd/worker-agent` e `internal/agent/`), encargado de ejecutar contenedores, monitorear salud y métricas, gestionar secretos en RAM y sincronizarse por gRPC con el Control Plane.

---

# WORKER AGENT
## Fase 1: Gestión de Secretos en RAM (`internal/agent/secrets`)
- [X] Crear estructura `SecretManager` con directorio raíz `/dev/shm/paas` (`tmpfs` en memoria RAM, sin escritura en disco).
- [X] Implementar método `Prepare(placementID string, version uint32, files []*pb.SecretFile) ([]VolumeBinding, error)`:
  - [X] Crear carpeta `/dev/shm/paas/<placement_id>-v<version>` con permisos `0700`.
  - [X] Escribir cada archivo secreto con permisos estrictos de solo lectura (`0400`).
  - [X] Devolver la lista de mapeos `(host_path -> container_path)` listos para montar en Docker como `:ro`.
- [X] Implementar método `Cleanup(placementID string, keepVersion uint32) error`:
  - [X] Eliminar directorios de versiones anteriores cuando un contenedor completa un Rolling Update.
  - [X] Eliminar todos los directorios asociados a un `placement_id` cuando se borra la réplica.

---

## Fase 2: Runtime de Contenedores (`internal/agent/runtime`)
- [X] Crear estructura `DockerRuntime` conectada al daemon local (`client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())`).
- [X] Implementar `EnsureImage(ctx context.Context, imageRef string) error`:
  - [X] Inspeccionar si la imagen existe localmente (`ImageInspect`).
  - [X] Si falta o termina en `:latest`, ejecutar `ImagePull` y consumir el `io.ReadCloser` hasta `EOF` para garantizar la descarga completa.
- [X] Implementar `RunContainer(ctx context.Context, placement *pb.Placement, secretMounts []VolumeBinding) (containerID string, hostPort uint32, err error)`:
  - [X] Asignar nombre determinista `paas-<app_slug>-<placement_id>-v<config_version>`.
  - [X] Inyectar etiquetas de control: `paas.managed=true`, `paas.placement.id`, `paas.app.id`, `paas.config.version`.
  - [X] Configurar puerto expuesto (`internal_port/tcp`) con binding dinámico en el host (`0.0.0.0:0`).
  - [X] Configurar límites cgroups: `NanoCPUs` (`cpu_millicores * 1_000_000`), `Memory`, `MemorySwap = Memory` (sin swap) y `PidsLimit: 256`.
  - [X] Configurar rotación de logs `json-file` (`max-size: 10m`, `max-file: 3`).
  - [X] Montar volúmenes persistentes y secretos en modo solo lectura (`:ro`).
  - [X] Arrancar el contenedor (`ContainerStart`) e inspeccionarlo (`ContainerInspect`) para extraer el puerto efímero asignado por el kernel.
- [X] Implementar `ListManaged(ctx context.Context) ([]ManagedContainer, error)` filtrando por `label=paas.managed=true`.
- [X] Implementar `StopAndRemove(ctx context.Context, containerID string) error` con timeout de drenado limpio (ej. 5s antes de `SIGKILL`).
- [X] Implementar `GetContainerStats(ctx context.Context, containerID string) (cpuPercent float32, memoryMB uint64, err error)` usando `ContainerStatsOneShot`.
- [X] Implementar `StreamLogs(ctx context.Context, containerID string, out chan<- *pb.LogChunk) error` leyendo `ContainerLogs` con `Follow: true` y demultiplexando `stdout` y `stderr`.

---

## Fase 3: Sondeos de Salud Locales (`internal/agent/health`)
- [X] Crear estructura `HealthProber` con mapa concurrente (`sync.RWMutex`) de `placement_id -> HealthRecord`.
- [X] Implementar bucle de sondeo cada 5 segundos para todos los contenedores activos en estado `running`:
  - [X] Ejecutar petición `GET http://127.0.0.1:<host_port><health_path>` con `http.Client` (timeout `2s`).
  - [X] Inicializar contenedores nuevos en estado `"starting"`.
  - [X] Transicionar a `"healthy"` tras **2 respuestas HTTP 2xx consecutivas**.
  - [X] Transicionar a `"unhealthy"` tras **3 fallos consecutivos** (timeout, error de conexión o status >= 500).
- [X] Exponer método `GetStatus(placementID string) string` y `Remove(placementID string)` para el reconciliador.

---

## Fase 4: Telemetría del Servidor (`internal/agent/telemetry`)
- [X] Implementar `CollectNodeMetrics(ctx context.Context) (*pb.NodeMetrics, error)`:
  - [X] Obtener núcleos lógicos y porcentaje de CPU global (`gopsutil/v4/cpu`).
  - [X] Obtener RAM total y RAM disponible real (`mem.VirtualMemory().Available`, no `Free`).
  - [X] Obtener disco total y libre en `/` (`disk.Usage("/")`).
  - [X] Obtener uptime del sistema (`host.Uptime()`).
  - [X] Leer temperatura del SoC en `/sys/class/thermal/thermal_zone0/temp` y dividir entre `1000.0` (devolver `0.0` si no existe el sensor).

---

## Fase 5: Bucle de Reconciliación Local (`internal/agent/reconciler`)
- [X] Crear estructura `Reconciler` que mantenga:
  - [X] Último `DesiredStateUpdate` recibido (`sync.RWMutex`).
  - [X] Mapa de fallos y tiempos de espera para *Exponential Backoff* (`2s -> 4s -> 8s -> max 60s`).
- [X] Implementar `ReconcileOnce(ctx context.Context)` disparado cada 3 segundos y al recibir cambios desde gRPC:
  - [X] **Limpieza de huérfanos:** Detener y borrar cualquier contenedor con `paas.managed=true` cuyo `placement_id` ya no exista en la lista deseada, limpiando sus secretos en `/dev/shm`.
  - [X] **Creación de faltantes:** Si un `Placement` deseado no tiene contenedor en Docker, comprobar el *backoff*, descargar imagen, preparar secretos y arrancarlo.
  - [X] **Auto-reparación (Self-Healing):** Si un contenedor está en estado `exited` o `dead`, eliminarlo y recrearlo respetando el *backoff*.
  - [X] **Rolling Update local (`observed_config_version != spec.config_version`):**
    - [X] Levantar la nueva versión (`v_new`) en paralelo manteniendo viva `v_old`.
    - [X] Esperar a que `HealthProber` reporte `"healthy"` para `v_new`.
    - [X] Esperar una breve pausa, detener `v_old` y limpiar sus secretos antiguos. Esto no coordina el tráfico con un proxy ni garantiza disponibilidad.
- [X] Implementar `BuildObservedPlacements(ctx context.Context) []*pb.Placement` combinando estado de Docker, métricas puntualizadas y resultado de `HealthProber`.

---

## Fase 6: Punto de Entrada y Túnel gRPC (`cmd/worker-agent/main.go`)
- [X] Cargar configuración desde variables de entorno (`CONTROL_PLANE_ADDR`, `JOIN_TOKEN`, `WG_IP`, `DATA_DIR`).
- [X] Implementar persistencia de `NODE_ID`: leer UUID desde `<DATA_DIR>/node_id` o generar uno nuevo en el primer arranque.
- [X] Arrancar `HealthProber` y `Reconciler` en goroutines independientes antes de conectar a la red (permite recuperación autónoma si el Control Plane está caído).
- [X] Implementar bucle principal de conexión gRPC (`connectAndSync`):
  - [X] Conectar con `grpc.NewClient` hacia `CONTROL_PLANE_ADDR` y abrir stream `StreamSync(ctx)`.
  - [X] Enviar inmediatamente el mensaje `Handshake` (`node_id`, `join_token`, `hostname`, `wg_ip`, `runtime.GOARCH`).
  - [X] **Goroutine emisora:** Multiplexar envío de `Heartbeat` cada 5 segundos (`time.NewTicker`) y líneas de `LogChunk` desde un canal bufferizado.
  - [X] **Goroutine receptora:** Escuchar mensajes `ControlToAgent`:
    - [X] Si llega `DesiredStateUpdate`, actualizar el estado deseado en el `Reconciler` y disparar reconciliación inmediata.
    - [X] Si llega `LogStreamCommand`, iniciar o cancelar con `context.WithCancel` la goroutine de `StreamLogs` para ese `placement_id`.
  - [X] **Reconexión automática:** Si el stream se corta, cancelar las goroutines de red y volver a conectar con backoff. Con `SELF_FENCING=true`, el agente intenta detener todos los contenedores gestionados antes de reconectar.

---

## Pruebas
- Monitorizar con ```watch -n 2 "ps -o pid,rss,vsz,%cpu,comm -p PID"```


# CONTROL PLANE

## Despliegue desde código fuente

Al crear o actualizar con `POST /api/v1/apps` o `PUT /api/v1/apps/{app_id}`, proporciona una imagen de Docker Hub en `image` **o** una fuente en `build`, pero no ambas. Para fuente, consulta [examples/app.json](./examples/app.json): `build` contiene el repositorio HTTPS, la rama y el directorio a construir; no envíes `build.image`, pues el control plane genera el destino. Por defecto se usa la rama predeterminada; `branch` selecciona otra, `revision` fija un commit completo y `path` selecciona un subdirectorio. La ruta no puede salir del repositorio. Las ramas se resuelven al iniciar cada intento; usa `revision` para fijar el código. Las respuestas incluyen la imagen activa y el destino generado; omítelos al enviar una actualización desde fuente.

`POST /api/v1/deployments` recibe `{"app_id":"ID"}`. Para una app desde fuente, construye automáticamente si aún no hay imagen publicada; en otro caso redespliega la última publicada. Para una app con `image`, descarga la referencia de Docker Hub aunque exista en caché. Con `{"app_id":"ID","build":true}` fuerza una nueva construcción desde `build`. Las réplicas y migraciones de una app nueva desde fuente esperan a que la imagen esté disponible. Se mantienen los secretos, variables, volúmenes y política de réplicas de la app. Para construir, `target_arch` debe ser `amd64` o `arm64`.

La referencia de imagen publicada se conserva en SQLite junto con el estado y la fecha de publicación de cada construcción; consulta `GET /api/v1/deployments?app_id=ID`. Todavía no existe una operación de rollback. Un tag mutable como `latest` puede cambiar durante el rollout y no identifica una imagen inmutable.

Configura TLS gRPC (`GRPC_TLS_CERT`/`GRPC_TLS_KEY` o `GRPC_TLS_AUTO_DIR`), `NODE_TOKENS` y `BUILD_REGISTRY` en el control plane. `BUILD_REGISTRY` es el host y puerto del registry privado compartido (por ejemplo, `registry.example.com`), accesible desde el control plane y los agentes; no incluyas esquema ni ruta. Cada agente debe tener su `node_id` persistente en `DATA_DIR/node_id`, su token individual como `JOIN_TOKEN`, `CONTROL_PLANE_CA` con la CA correspondiente y `PRIVATE_REGISTRY` con el mismo host y puerto. Configura previamente las credenciales de Docker para ese usuario mediante `docker login`. El registry debe usar HTTPS, exigir autenticación y limitar sus permisos a los agentes: Vira no configura ni verifica la política de acceso del registry.

En cada agente que pueda construir, instala Git, Nixpacks y Docker y configura además `BUILD_REGISTRY` con el mismo host y puerto. El control plane asigna el trabajo automáticamente al primer constructor conectado con registry y arquitectura compatibles. Git, Nixpacks y `docker push` se ejecutan como procesos separados, con un límite de 30 minutos por intento; `docker pull` usa las credenciales locales para el registry privado. La construcción ejecuta código del repositorio: usa únicamente fuentes y agentes de confianza. No incluyas credenciales en el manifiesto.

Nixpacks está en [modo de mantenimiento](https://nixpacks.com/docs/install); tenlo en cuenta al elegir versiones y dependencias de las aplicaciones.

```sh
curl -X POST http://127.0.0.1:8080/api/v1/deployments \
  -H "Authorization: Bearer $API_TOKEN" -H 'Content-Type: application/json' \
  -d '{"app_id":"ID","build":true}'
curl -H "Authorization: Bearer $API_TOKEN" http://127.0.0.1:8080/api/v1/deployments/ID
```

La respuesta inicial contiene el identificador y `queued` para una construcción o `published` si no se construye; el estado puede ser `building`, `published`, `succeeded` o `failed`. `succeeded` indica que se ha actualizado la configuración deseada, no que las réplicas ya estén sanas. Si la aplicación cambia mientras se prepara el despliegue, este falla en vez de sobrescribirla. Los agentes antiguos no reciben revisiones que exigen actualizar la imagen; actualízalos antes de redesplegar.

## Fases 1 y 2: SQLite y sincronización de agentes

El control plane vive en `cmd/control-plane` y comparte `internal/controlplane` entre Gin (REST) y gRPC. SQLite usa WAL y una conexión para serializar escrituras.

### Panel local

El panel Svelte se incluye en el binario del control plane y escucha por defecto en `http://127.0.0.1:8081`; `DASHBOARD_ADDR` permite cambiar el puerto o la dirección, siempre que sea loopback. No expongas este servidor HTTP mediante un proxy remoto: el panel aún no admite HTTPS ni sesiones seguras para acceso remoto. La API y gRPC mantienen sus credenciales y direcciones anteriores.

Al abrir un panel sin usuarios, el formulario de registro crea el primer administrador. Completa este paso antes de compartir el acceso local a la máquina: cualquier usuario local capaz de acceder al panel puede crear esa primera cuenta. Una vez creada, el registro inicial se cierra y los administradores autenticados pueden crear usuarios con rol `admin` o `viewer` desde el panel.

Como alternativa, crea usuarios desde una terminal local, usando la misma configuración y `SQLITE_PATH` que el control plane:

```sh
go run ./cmd/control-plane create-user admin admin
# Opcional: usuario de solo lectura
go run ./cmd/control-plane create-user lector viewer
```

El comando solicita y confirma la contraseña sin mostrarla; debe tener entre 12 y 1024 bytes. Los usuarios se guardan en SQLite con contraseñas derivadas mediante Argon2id. `admin` puede consultar nodos, administrar usuarios y crear, actualizar o borrar aplicaciones; `viewer` solo puede consultar. Los lectores pueden ver la configuración de las aplicaciones, incluidas las variables de entorno, por lo que estas no deben contener secretos. No hay recuperación de contraseña ni edición o eliminación de usuarios desde el panel. Las sesiones caducan a las 12 horas.

El panel Svelte y TypeScript consulta nodos y placements y permite gestionar aplicaciones mediante formularios, incluyendo réplicas, variables, secretos y volúmenes compartidos. Los secretos guardados no se muestran; se pueden añadir, sustituir por nombre o eliminar sin modificar los demás. El aprovisionamiento automático de nodos por SSH aún no está disponible. El diseño de usuario y permisos es independiente del token de administración de la API. Para reconstruir los archivos integrados después de editar [web/](./web/), ejecuta `make web-build`; esto requiere Node.js y npm. Los archivos compilados se incluyen en el repositorio para que la compilación Go no requiera Node.

Para desarrollar el panel, configura `control-plane.env` (o genera un laboratorio con `make setup-local`), instala las dependencias con `npm ci --prefix web` y ejecuta `make dev` desde la raíz. El comando arranca el control plane y Vite en `http://127.0.0.1:5173`, con recarga en caliente y un proxy de `/api` al servidor local del panel (`DASHBOARD_ADDR`). Registra el primer administrador desde el navegador y detén ambos procesos con Ctrl+C. Para ejecutar solo Vite con un control plane ya arrancado, usa `npm run dev --prefix web`.

El administrador puede comprobar la conexión SSH a un servidor sin modificarlo: configura `SSH_IDENTITY_FILE` con la ruta de una clave privada sin contraseña y `SSH_KNOWN_HOSTS_FILE` con un archivo `known_hosts` cuya huella se haya verificado previamente por un canal de confianza. La prueba rechaza hosts desconocidos o cuya clave haya cambiado. Solo consulta el kernel, la arquitectura y el identificador de distribución; no instala paquetes, no configura WireGuard ni incorpora el nodo al clúster.

Al actualizar una aplicación, la API acepta `secret_changes` con `upsert` (secretos completos, incluido `content_base64`) y `delete` (nombres). Los cambios se aplican atómicamente a los secretos existentes; no puede combinarse con `secrets`, que sigue reemplazando la lista completa. No se devuelve el contenido de los secretos.

1. En el control plane, configura `control-plane.env` con credenciales fuertes y distintas y ejecuta `go run ./cmd/control-plane` desde su directorio. Si ese fichero no existe, se conserva la compatibilidad con `.env`. El agente usa su propio `agent.env`. Ambos son opcionales, están excluidos de Git y un archivo mal formado impide arrancar; las variables del proceso prevalecen, incluso si están vacías. Para generar ambos con credenciales privadas de prueba, consulta [la guía local](docs/desarrollo-local.md). Por defecto, REST escucha en `127.0.0.1:8080`, gRPC en `127.0.0.1:50051` y SQLite guarda los datos en `control-plane.db`; pueden cambiarse con `HTTP_ADDR`, `GRPC_ADDR` y `SQLITE_PATH`.
2. Para agentes remotos, pon `GRPC_ADDR` en la IP WireGuard del control plane y limita el puerto a esa red. Por defecto gRPC no añade TLS. Mantén REST en loopback o detrás de un proxy HTTPS; la API permite ejecutar workloads y debe reservarse para administradores de confianza.
3. En el modo sin TLS, en el nodo con Docker exporta `CONTROL_PLANE_ADDR` (IP WireGuard del control plane y puerto), el mismo `JOIN_TOKEN` y `WG_IP` (IP WireGuard del nodo). Ejecuta `go run ./cmd/agent`. `DATA_DIR` guarda la identidad persistente y por defecto es `/var/lib/paas`.

### TLS opcional para gRPC

Para proteger el canal de control sin depender exclusivamente de WireGuard, configura `GRPC_TLS_CERT` y `GRPC_TLS_KEY` con el certificado PEM del servidor y su clave privada. Como alternativa, configura `GRPC_TLS_AUTO_DIR` con un directorio persistente privado y `GRPC_TLS_SERVER_NAME` con el nombre DNS o IP usado por los agentes: el control plane genera una CA y un certificado del servidor en el primer arranque y reutiliza la identidad en los siguientes. No combines ambas opciones.

El certificado debe incluir en sus SAN el nombre DNS o la IP utilizados por `CONTROL_PLANE_ADDR`. Distribuye por un canal de confianza el certificado público de la CA que firmó el certificado del servidor (en modo automático, `ca.crt` dentro de `GRPC_TLS_AUTO_DIR`) y configura su ruta en `CONTROL_PLANE_CA` en cada agente. No distribuyas las claves privadas; en modo automático están en `identity.json`, protegido con permisos `0600`. Conserva una copia segura del directorio: perderlo y generar una CA nueva obliga a redistribuir la confianza. El certificado generado del servidor tiene una validez de un año y todavía no se renueva automáticamente; configura uno externo antes de que caduque.

Con TLS activado, cada nodo debe tener un token individual en `NODE_TOKENS` y usarlo como `JOIN_TOKEN`; el token compartido ya no permite registrar nodos. Provisiona previamente el ID en `<DATA_DIR>/node_id` o consulta la sección de secretos para el procedimiento existente. Sin estas variables se conserva el comportamiento anterior: gRPC sin TLS sobre una red WireGuard configurada externamente. TLS no crea interfaces, asigna IPs ni configura una red entre contenedores.

### Malla WireGuard gestionada

La malla es opcional: configura `MESH_ENABLED=true` en el control plane y en **todos** sus agentes. El control plane debe usar TLS y tokens individuales. El canal inicial gRPC utiliza TLS; los agentes reciben sus direcciones y pares por ese canal. Para el alta inicial, `GRPC_ADDR` debe escuchar en una dirección accesible antes de crear la malla, por ejemplo `0.0.0.0:50051`, con el puerto protegido por TLS y el firewall. Si el proxy corre en la máquina del control plane, ejecuta también allí un agente para que esa máquina forme parte de la malla.

Por defecto se reservan `10.245.0.0/16` para nodos y `10.246.0.0/16` para contenedores. Antes de activar la malla, comprueba que no se solapan con ninguna red, ruta o red Docker de los hosts. Puedes cambiarlos en el control plane con `MESH_NODE_CIDR` y `MESH_CONTAINER_CIDR`: ambos deben ser redes IPv4 privadas `/16` distintas. El control plane los guarda en SQLite y rechaza cambios posteriores. Cada nodo recibe una IP estable y una subred `/24`; se admiten hasta 256 nodos. Las asignaciones no se reutilizan automáticamente.

En cada nodo Linux se necesita WireGuard en el kernel, `ip`, `iptables`, `sysctl`, Docker con el backend iptables y la cadena `DOCKER-USER`, y privilegios para administrar la red y Docker. Permite UDP `WG_PORT` entre todos los nodos (por defecto `51820`) también en firewalls externos. El control plane debe ser accesible inicialmente por su puerto gRPC con TLS. En el agente configura:

- `CONTROL_PLANE_ADDR`: nombre DNS o IP y puerto gRPC que coincidan con el certificado.
- `CONTROL_PLANE_CA`: ruta al certificado público de la CA distribuido por un canal de confianza.
- `DATA_DIR`: directorio persistente que contiene `node_id` y la clave privada `wireguard.key`; conserva ambos y no compartas la clave.
- `JOIN_TOKEN`: token individual asociado a ese `node_id` en `NODE_TOKENS`. Provisiona el ID en `<DATA_DIR>/node_id` antes del arranque.
- `MESH_ENABLED=true`. No se necesita `WG_IP`: el control plane la asigna.
- Opcionalmente, `WG_PORT` y `WG_ENDPOINT_IP`, una IPv4 alcanzable por los demás nodos. Si se omite, se usa la IP de origen observada por el control plane. Configúrala expresamente si el agente conecta por loopback, mediante un proxy o si esa IP no es la correcta; en particular, suele ser necesaria para el agente situado en el propio control plane.

Al activar la malla, el agente detiene y elimina sus contenedores gestionados para recrearlos en el bridge `vira-mesh`, con MTU 1420 y direcciones de su subred. Los puertos publicados se vinculan únicamente a la IP WireGuard del nodo. El estado observado de cada placement incluye `container_ip`, consultable mediante `GET /api/v1/nodes/:nodeID/placements`; estas IP de contenedor pueden cambiar al recrearlo. Los contenedores del mismo host se comunican por el bridge local, sin pasar por WireGuard. El DNS interno optativo se describe más abajo.

El agente crea `vira-wg0`, rutas y reglas iptables para enviar por WireGuard el tráfico hacia los rangos de la malla y bloquear rutas alternativas; también habilita el forwarding IPv4. Las reglas permanecen si el agente se detiene, para no dejar una ruta de salida sin cifrar. Para retirar la malla, un administrador debe inspeccionar y retirar individualmente los recursos y reglas marcados `vira-infra-mesh` una vez detenidos los workloads. No se eliminan reglas ajenas. Quitar un nodo de `NODE_TOKENS` y reiniciar el control plane deja de anunciarlo a los pares cuando estos se reconectan o actualizan; no libera su asignación.

El cifrado y las restricciones descritos se aplican al tráfico que usa las IP de la malla. WireGuard no cifra automáticamente conexiones hechas a direcciones públicas u otras redes, ni el tráfico local entre contenedores; las aplicaciones deben usar las direcciones de la malla para comunicarse entre nodos.

| REST | Operación |
| --- | --- |
| `GET /healthz` | Comprueba disponibilidad de SQLite; no requiere token. |
| `GET /api/v1/nodes` | Nodos, métricas y último heartbeat; muestra `offline` tras 15 s sin contacto. |
| `GET /api/v1/nodes/:nodeID/placements` | Revisión y configuración deseada junto con el último estado observado. |
| `PUT /api/v1/nodes/:nodeID/placements` | Reemplaza la lista de placements manuales de un nodo. No modifica los gestionados por una app. |
| `GET /api/v1/apps` | Lista las apps, sus réplicas, secretos y volúmenes configurados. |
| `POST /api/v1/apps` | Crea una app y sus réplicas. |
| `GET`, `PUT`, `DELETE /api/v1/apps/:appID` | Consulta, actualiza o elimina una app. |

Las rutas `/api/v1` requieren `Authorization: Bearer <API_TOKEN>`. Ejemplo de asignación, usando un identificador de `GET /api/v1/nodes`:

```sh
curl -X PUT "http://127.0.0.1:8080/api/v1/nodes/$NODE_ID/placements" \
  -H "Authorization: Bearer $API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"placements":[{"placement_id":"web-1","app_id":"web","spec":{"app_slug":"web","image":"nginx:1.28","config_version":1,"internal_port":80}}]}'
```

Usa `{"placements":[]}` para retirar las asignaciones manuales del nodo. Incrementa `config_version` cuando cambies la configuración de una réplica manual existente. El agente recibe la lista inmediatamente al registrarse o reconectar y, si está conectado, recoge cambios con el siguiente heartbeat (cada 5 s). Sus reportes no modifican la configuración deseada.

### Aplicaciones, réplicas y secretos

SQLite ejecuta al arrancar las migraciones versionadas de `internal/controlplane/migrations`. Las bases existentes conservan sus nodos y placements manuales; haz una copia de seguridad antes de actualizar una instalación.

#### Volúmenes compartidos GlusterFS

GlusterFS debe estar aprovisionado y montado previamente por el administrador en cada nodo que pueda ejecutar la aplicación. En cada agente configura `SHARED_STORAGE_ROOT` con la ruta del punto de montaje; el valor predeterminado es `/var/lib/paas/shared-storage`. El agente solo acepta un mount cuyo tipo reportado por Linux sea `fuse.glusterfs` o `glusterfs`; si no está montado, el contenedor no arranca y evita escribir los datos en el disco local por accidente.

Declara volúmenes en la configuración de una aplicación con `name`, `container_path` y opcionalmente `read_only`, por ejemplo:

```json
"volumes": [
  {"name": "data", "container_path": "/var/lib/web"},
  {"name": "assets", "container_path": "/srv/assets", "read_only": true}
]
```

Cada réplica monta el mismo directorio GlusterFS `<SHARED_STORAGE_ROOT>/<app_id>/<name>`, por lo que ve los datos compartidos aunque se reprograme en otro nodo. El agente crea estos subdirectorios cuando arranca el contenedor. Cambiar o quitar un volumen, o eliminar la aplicación, no borra los datos; la limpieza y las copias de seguridad quedan a cargo del administrador. Un cambio de volumen incrementa `config_version` y participa en el rolling update normal.

Elige un `node_id` registrado para cada réplica. Los `placement_id` son únicos en todo el clúster:

```sh
curl -X POST http://127.0.0.1:8080/api/v1/apps \
  -H "Authorization: Bearer $API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "slug": "web", "image": "nginx:1.28", "internal_port": 80,
    "health_path": "/", "cpu_millicores": 250, "memory_bytes": 67108864,
    "replicas": [
      {"placement_id": "web-a", "node_id": "node-a"},
      {"placement_id": "web-b", "node_id": "node-b"}
    ]
  }'
```

`PUT` reemplaza la configuración y la lista de réplicas e incrementa automáticamente `config_version`. Envía `"replicas":[]` para retirar todas las réplicas sin borrar la app. Si omites `secrets` se conservan; `"secrets":[]` los elimina. Cada elemento de `secrets` acepta `filename`, `mount_path` absoluto y `content_base64`. Base64 es solo el formato de entrada: SQLite guarda el contenido cifrado con AES-256-GCM. REST solo muestra el nombre y la ruta de montaje. No uses `env_vars` para secretos.

Configura `APP_SECRETS_KEY` con 32 bytes en base64 (por ejemplo, generados con `openssl rand -base64 32`), mantenla fuera de SQLite y conserva una copia segura. Para asignar una app con secretos, provisiona cada nodo en `NODE_TOKENS` como un objeto JSON `{"node_id":"token-único-del-nodo"}`. Usa tokens aleatorios de al menos 32 caracteres (por ejemplo, `openssl rand -hex 32`) y configura el `JOIN_TOKEN` de cada agente con su token individual; el `JOIN_TOKEN` compartido del control plane ya no autentica esos nodos. Puedes obtener el ID registrando primero el nodo sin secretos o provisionar `<DATA_DIR>/node_id` explícitamente antes de arrancarlo. Los secretos se transmiten al agente por gRPC, que debe protegerse con TLS o una red WireGuard privada, y se montan como archivos de solo lectura.

`internal/controlplane` sigue una arquitectura limpia por capas:

- `models/`: entidades y errores de dominio.
- `services/`: reglas de negocio (incluidos el planificador y las rutas) y las interfaces de repositorio que necesitan, con sus límites transaccionales.
- `repository/`: implementaciones SQLite de esas interfaces; aquí va el SQL.
- `handlers/rest` y `handlers/rpc`: adaptadores Gin y gRPC.
- `proxy/`: adaptador de Caddy y Traefik.
- `events/`: señales internas entre componentes.
- El paquete raíz (`store.go`, `server.go`, `workers.go`) solo ensambla las piezas.

Los handlers y el proxy dependen de los servicios, y los servicios de los modelos; los servicios no importan `repository` ni los adaptadores. La configuración está en `config/` y las migraciones en `migrations/`.

Para verificar la reconciliación local y el control plane, ejecuta `go test ./internal/agent/health ./internal/agent/reconciler ./internal/controlplane`. Las pruebas ejercitan la recuperación tras la caída de un contenedor, el reemplazo solo cuando la nueva versión está sana, y la publicación de estados observados por gRPC y REST con SQLite real. La prueba del reconciliador simula Docker; no hace falta levantar un daemon para este comando.

Si una réplica estable pasa a `unhealthy`, el agente intenta eliminar el contenedor y lo recrea tras el periodo de espera de reintento. No crea otro si Docker no confirma la eliminación. Durante un rolling update se conserva la versión anterior hasta que la nueva esté sana o expire el plazo del despliegue.

### Planificación y autoescalado experimentales

Por defecto, una aplicación se planifica con una réplica fija y HPA desactivado. Usa `replica_count` para configurar otro número fijo, o `autoscaling` para activar HPA:

```json
{
  "slug": "web", "image": "nginx:1.28", "internal_port": 80,
  "health_path": "/", "cpu_millicores": 500, "memory_bytes": 67108864,
  "target_arch": "amd64",
  "autoscaling": {"target_cpu_percent": 70, "target_memory_percent": 80}
}
```

El ejemplo es el cuerpo de `POST /api/v1/apps`. `target_arch` es opcional; se admiten `amd64` y `arm64`. HPA requiere ambos objetivos de 1–100 %, y admite `min_replicas` y `max_replicas` opcionales (1 y 5 por defecto; máximo permitido 100). `desired_replicas` es de solo lectura. Para desactivar HPA, omite `autoscaling` y usa `replica_count`; no combines ambos. Se puede alternar entre réplicas fijas y HPA mediante PUT.

El scheduler reacciona a cambios confirmados de aplicaciones, placements y heartbeats, además de evaluar periódicamente cada 5 s como respaldo. Los cambios de estado deseado se envían a los agentes conectados sin esperar al siguiente heartbeat; la disponibilidad de métricas y salud sigue dependiendo de los heartbeats. Solo asigna nodos online con métricas, capacidad, token individual en `NODE_TOKENS` y `SELF_FENCING=true` en el agente, salvo la excepción de disponibilidad documentada más abajo. Distribuye réplicas entre nodos cuando puede. HPA necesita muestras válidas de todas las réplicas sanas y actuales; toma la mayor recomendación de CPU y memoria, normalizadas a `cpu_millicores` y `memory_bytes`, y aplica 60 s de espera entre subidas y 180 s entre bajadas. La memoria usa el working set de Docker cuando está disponible. Este algoritmo conservador no implementa todas las políticas de Kubernetes HPA. Actualiza los agentes: los antiguos no proporcionan la muestra de memoria y no se escala hasta recibirla. Sin capacidad, quedan menos réplicas ejecutándose que las deseadas.

Al actualizar la base de datos, las aplicaciones existentes pasan a réplicas fijas conservando la cantidad deseada; el HPA anterior de solo CPU queda desactivado. Las asignaciones manuales existentes se incorporan al scheduler conservando sus identificadores y nodos iniciales. Haz copia de seguridad antes de actualizar.

Tras 60 s sin heartbeat se intenta reasignar una réplica. El agente con self-fencing intenta detener **todos** sus contenedores gestionados al perder el control plane y antes de reconectar. Esto es **best effort**: si el agente o Docker falla, o el nodo queda aislado, pueden existir réplicas duplicadas y no es seguro para cargas que requieren exclusión estricta. El self-fencing está desactivado por defecto.

Las actualizaciones automáticas conservan revisiones y secretos cifrados históricos y avanzan una réplica cada vez. Las revisiones históricas aún no se eliminan automáticamente.

### DNS interno y comprobación TCP

En una malla gestionada, una app puede anunciar un nombre explícito y único con `"internal_name":"postgres"`; otras apps de la malla podrán resolver `postgres.internal`. Los nombres admiten letras minúsculas, dígitos y guiones, con un máximo de 63 caracteres. No se publica ningún nombre por defecto. El catálogo incluye únicamente IP de contenedores sanos de nodos conectados; las actualizaciones dependen de los heartbeats y de la sincronización de la malla.

Para activar la resolución en un agente configura `MESH_ENABLED=true` e `INTERNAL_DNS_ENABLED=true`. El agente escucha DNS UDP y TCP en el puerto 53 del gateway del bridge Docker gestionado y limita las consultas a su subred local. Necesita permiso para abrir ese puerto y un firewall que permita el tráfico desde los contenedores. Las consultas ajenas a `.internal` se reenvían a los DNS de `/etc/resolv.conf` del nodo; `INTERNAL_DNS_UPSTREAM` permite indicar una lista de IP separadas por comas. Comprueba que esos DNS sean accesibles desde el nodo. Si no se puede arrancar el resolvedor, el agente falla explícitamente. Solo los contenedores creados o sustituidos después de activar esta opción reciben la configuración DNS; no se recrean automáticamente los existentes.

Las respuestas A contienen las IP sanas en orden rotatorio y TTL de 5 s. **DNS no es un balanceador por conexión**: el reparto, la caché y los reintentos dependen de cada cliente. Se conserva en memoria el último catálogo válido si se pierde la conexión con el control plane; puede contener IP obsoletas, y no sobrevive al reinicio del agente. Durante un rollout pueden fallar conexiones a direcciones cacheadas, especialmente en clientes que ignoran el TTL.

Para un servicio TCP sin HTTP, usa `"health_protocol":"tcp"` y omite `health_path`. El agente considera sana la réplica tras dos conexiones TCP consecutivas y no sana tras dos fallos; una conexión aceptada no garantiza que la aplicación esté lista para realizar operaciones. El valor predeterminado sigue siendo HTTP. Actualiza los agentes antes de usar este protocolo: el scheduler solo selecciona nodos que anuncian soporte TCP. Por ejemplo, este es el cuerpo de `POST /api/v1/apps` para una imagen PostgreSQL ya configurada:

```json
{
  "slug": "postgres", "image": "registry.example.com/postgres:16",
  "internal_name": "postgres", "internal_port": 5432, "health_protocol": "tcp",
  "cpu_millicores": 500, "memory_bytes": 536870912,
  "replica_count": 1
}
```

La preferencia predeterminada sigue siendo self-fencing. Para **priorizar disponibilidad sobre exclusión** durante una partición, configura `MESH_AVAILABILITY_MODE=true` en los agentes y `ALLOW_UNFENCED_NODES=true` en el control plane. Esto permite mantener contenedores aislados y reasignar réplicas a otros nodos; al reiniciar un agente de malla se detienen los contenedores gestionados antes de reconectar. **Puede producir réplicas duplicadas y corrupción de datos, especialmente en bases de datos y volúmenes compartidos**; no lo uses para cargas que necesiten un único escritor sin un mecanismo externo de exclusión. Las rutas públicas siguen exigiendo self-fencing. Estas opciones no proporcionan HA del control plane ni garantizan disponibilidad.

### Rutas y TLS con un proxy externo

Se admite una instancia externa de **Traefik o Caddy**, seleccionada al arrancar el control plane con `ROUTE_PROXY=traefik` o `ROUTE_PROXY=caddy`. Añade `"domain":"app.example.com"` al JSON de la aplicación para publicarla. El dominio debe ser único y estar en minúsculas. Se puede sustituir mediante `PUT /api/v1/apps/{app_id}` enviando la configuración completa; si únicamente cambia el dominio, no se recrean los contenedores ni se ejecutan migraciones. El proxy aplica el cambio de forma asíncrona (normalmente en su siguiente reconciliación); el dominio anterior deja de funcionar al aplicar el nuevo, sin periodo de coexistencia. Configura antes el DNS y ten en cuenta que la confirmación de la API no garantiza que el proxy lo haya aplicado ni que el certificado se haya emitido. Para eliminar una ruta hay que eliminar la aplicación. Los nodos de aplicaciones con dominio deben tener el agente actualizado, `SELF_FENCING=true` y un token individual.

El proxy debe poder acceder a los puertos publicados de los contenedores en las IP WireGuard de los nodos. Configura el DNS del dominio hacia el proxy, abre los puertos necesarios para HTTPS y el desafío ACME, y conserva el almacenamiento de certificados del proxy. El proxy obtiene y renueva los certificados; el control plane no guarda claves TLS.

#### Servicios internos y puertos TCP/UDP públicos

Sin `domain` ni `public_port`, la aplicación no crea ninguna ruta pública. Con la malla y `internal_name`, los demás contenedores pueden acceder mediante `<nombre>.internal:<internal_port>`. Al crear nuevos contenedores **sin malla y sin ruta pública**, el puerto efímero se vincula ahora a `127.0.0.1`, no a todas las interfaces: cualquier acceso directo anterior desde otros equipos dejará de funcionar al recrearlos. Los contenedores ya existentes conservan sus bindings hasta ser sustituidos. Sin malla, las rutas HTTP públicas existentes siguen vinculando el puerto backend a todas las interfaces; protégelo con un firewall o utiliza la malla para evitar accesos directos al backend.

`transport_protocol` admite `tcp` (predeterminado) o `udp`, para un único puerto de servicio por aplicación. UDP requiere malla gestionada y `health_port`, un puerto **TCP del contenedor** distinto de la comprobación del servicio; puede usar el mismo número que el puerto UDP. El agente comprueba ese puerto directamente en la IP del contenedor mediante HTTP o TCP según `health_protocol`. La aplicación debe escuchar en una dirección accesible desde el host, no solo en el loopback del contenedor. Un chequeo HTTP/TCP separado no verifica que UDP responda correctamente. En TCP, `health_port` también es opcional; si se omite se comprueba el puerto del servicio. El protocolo de transporte y el puerto de salud no pueden modificarse después de crear la app: para cambiarlos hay que crear otra.

Para publicar TCP o UDP, configura `ROUTE_PROXY=traefik`, activa la malla y utiliza agentes actualizados con token individual y self-fencing. Añade `public_port` a la app; el par puerto/protocolo debe ser único. No se puede combinar con `domain`. Una vez activada, la ruta pública no puede cambiarse ni eliminarse sin eliminar la aplicación. La retirada y el borrado esperan a que Traefik aplique la configuración; las conexiones existentes pueden interrumpirse durante el rollout o tras el tiempo de drenado.

Traefik necesita un entry point **estático** por puerto y protocolo, nombrado `vira-tcp-<puerto>` o `vira-udp-<puerto>`. Por ejemplo, además de la configuración HTTPS de la siguiente sección:

```text
--entrypoints.vira-tcp-1883.address=:1883
--entrypoints.vira-udp-5353.address=:5353/udp
```

Reserva esos entry points para Vira, evita conflictos con otros routers y abre los puertos correspondientes en los firewalls. El control plane comprueba el entry point, router y backends en la API de Traefik antes de completar una transición; mantener la API y el proveedor HTTP accesibles es necesario para los rollouts. Caddy sigue admitiendo únicamente las rutas HTTP/HTTPS. TCP se reenvía sin terminación TLS y UDP sin cifrado: la autenticación y el cifrado son responsabilidad del servicio o de infraestructura externa.

Ejemplo de cuerpo de `POST /api/v1/apps` para un servicio UDP con salud TCP:

```json
{
  "slug": "udp-service", "image": "registry.example.com/udp-service:v1",
  "internal_name": "udp-service", "internal_port": 5353,
  "transport_protocol": "udp", "health_protocol": "tcp", "health_port": 8080,
  "public_port": 5353, "cpu_millicores": 250, "memory_bytes": 268435456,
  "replica_count": 1
}
```

Omite `public_port` para mantenerlo interno. En los manifiestos de compilación se admiten `transport_protocol` y `health_port` en `app`; para publicar un puerto, actualiza después la aplicación mediante la API. El DNS interno devuelve IP de réplicas, no un balanceador UDP/TCP garantizado; los clientes deciden qué dirección usar.

Configura `PROXY_API_URL` con la URL privada de la API de la **misma instancia** que atiende el tráfico. Solo se permite HTTP en loopback; para acceso remoto usa HTTPS y `PROXY_API_TOKEN`, a través de un frontal autenticado que proteja la API administrativa. No expongas directamente ninguna API administrativa a Internet. La coordinación no admite varias instancias de proxy o un balanceador delante de ellas.

#### Traefik

Configura en Traefik un entry point TLS y un resolvedor ACME, por ejemplo `websecure` y `le`. Habilita su API de lectura en una interfaz privada y su proveedor HTTP, con un token aleatorio de al menos 32 caracteres:

```yaml
providers:
  http:
    endpoint: "https://control-plane.example.net/internal/traefik"
    pollInterval: 5s
    headers:
      Authorization: "Bearer <TRAEFIK_PROVIDER_TOKEN>"
```

La URL del proveedor debe ir por HTTPS o por un túnel privado de confianza; el endpoint incluye direcciones internas de los backends. Configura además en el control plane `TRAEFIK_PROVIDER_TOKEN`, `TRAEFIK_CERT_RESOLVER=le`, `TRAEFIK_ENTRYPOINT=websecure` y `PROXY_API_URL` apuntando a la API de esa instancia. Traefik debe tener definidos por separado el entry point, el resolvedor ACME y su almacenamiento persistente. El control plane comprueba en `/api/http/routers` y `/api/http/services` que Traefik haya aplicado la ruta antes de autorizar la retirada de un backend.

Para pruebas locales únicamente, `TRAEFIK_INSECURE_HTTP=true` usa HTTP con filtro de IP para nombres de prueba y HTTPS para el resto. Además de loopback, `TRAEFIK_LOCAL_ALLOWED_CIDRS` permite añadir orígenes explícitos; el laboratorio WSL añade la pasarela local. Configura por separado `TRAEFIK_HTTP_ENTRYPOINT` y `TRAEFIK_ENTRYPOINT`; el primero debe permitir el desafío HTTP-01 desde Internet si se desean certificados públicos. No uses este modo en producción. El laboratorio lo activa automáticamente: consulta [la guía local](docs/desarrollo-local.md). El TLS de gRPC es independiente.

#### Caddy

Configura un servidor HTTPS de Caddy con un `@id` y un array de rutas, por ejemplo:

```json
{"admin":{"listen":"127.0.0.1:2019"},"apps":{"http":{"servers":{"ingress":{"@id":"vira-ingress","listen":[":443"],"routes":[]}}}}}
```

En el control plane configura `PROXY_API_URL=http://127.0.0.1:2019` y `CADDY_SERVER_ID=vira-ingress`. Si están en máquinas distintas, protege la API con HTTPS y autenticación y configura `PROXY_API_TOKEN`. Caddy debe mantener habilitado Automatic HTTPS. El control plane actualiza únicamente las rutas de sus aplicaciones, preserva las demás y utiliza `ETag`/`If-Match` para no sobrescribir cambios concurrentes.

Reserva los identificadores Caddy `vira-<app_id>` para estas rutas y no configures el mismo dominio en otro proveedor o router del proxy. Se rechazan coincidencias explícitas con hosts de rutas ajenas de Caddy. Restringe por firewall el acceso a los puertos de los contenedores a la red privada del proxy.

El agente anuncia por separado el backend anterior y el nuevo. Cuando el nuevo está sano, el control plane cambia la ruta y espera confirmación del proxy antes de autorizar la retirada del antiguo. Si el nuevo falla, restaura la ruta anterior y espera confirmación antes de retirarlo. El escalado hacia abajo y la eliminación también retiran primero la ruta; después esperan 15 s antes de detener el contenedor. `DELETE` de una app con dominio responde `202` y `GET` muestra `deleting: true` hasta finalizar. Si el proxy falla, estas operaciones permanecen pendientes y se reintentan.

El drenaje es limitado a 15 s: conexiones de larga duración pueden interrumpirse. La confirmación del proxy no demuestra que ACME haya emitido el certificado ni garantiza disponibilidad durante fallos simultáneos, particiones o failover best effort. Consulta los logs del control plane y del proxy para detectar fallos de configuración o certificados. Las pruebas incluyen proxies reales aislados (`VIRA_PROXY_INTEGRATION=1 go test ./internal/controlplane -run '^TestRealProxyIntegration$'`), pero no un clúster real de varios agentes.

### Laboratorio automatizado con dos nodos y Caddy

Los scripts de `scripts/lab/` son **solo para un entorno de pruebas dedicado**. Necesitas tres máquinas o VM: un control plane y dos nodos, con el repositorio y la versión de Go indicada en `go.mod`; Docker accesible en cada máquina; y `python3`, `flock`, `openssl` y `curl` en el control plane. Los nodos también necesitan `python3` y `flock`. Se descargarán las imágenes de Caddy y nginx si faltan.

**Cada nodo debe tener un daemon Docker exclusivo para el laboratorio, sin otro agente ni contenedores gestionados.** `SELF_FENCING=true` puede detener *todos* los contenedores con `paas.managed=true` de ese daemon, incluso si pertenecen a otra instalación. El script comprueba la etiqueta antes de arrancar, pero no puede detectar todos los agentes ni impedir carreras con otros procesos. No ejecutes dos agentes contra el mismo daemon.

Configura previamente WireGuard y las rutas y firewalls entre las tres máquinas. Los siguientes ejemplos usan `10.99.0.1` para el control plane y `10.99.0.2`/`10.99.0.3` para los nodos: sustitúyelos por tus IP reales. Deben estar accesibles gRPC en `10.99.0.1:15051` desde los nodos y los puertos efímeros TCP publicados por Docker en las IP de los nodos desde el proxy. El control plane reserva localmente `127.0.0.1:18080` (REST), `127.0.0.1:12019` (administración Caddy) y `127.0.0.1:18443` (HTTPS). No expongas REST ni la administración del proxy.

En el control plane, ejecuta las pruebas locales y crea el laboratorio:

```bash
./scripts/lab/tests.sh
# Opcional: también prueba Caddy y Traefik reales en contenedores aislados.
./scripts/lab/tests.sh --proxies
./scripts/lab/control-plane.sh init 10.99.0.1
# Sustituye por el directorio exacto mostrado por init:
LAB=/tmp/vira-lab.REEMPLAZAR
./scripts/lab/control-plane.sh run "$LAB"
```

Deja esa terminal abierta. `init` genera un directorio privado con SQLite, claves, tokens y datos de Caddy; no lo compartas ni lo subas a Git. Copia **solo** `node-1.token` al primer nodo y `node-2.token` al segundo por un canal seguro, por ejemplo `scp` sobre SSH; no pegues los tokens en chats ni argumentos de comandos. En cada VM, desde el repositorio, ajusta la ruta al token transferido y ejecútalo en su propia terminal:

```bash
# Nodo 1
chmod 600 /ruta/privada/node-1.token
VIRA_LAB_ISOLATED_DOCKER=1 ./scripts/lab/agent.sh node-1 10.99.0.1 10.99.0.2 /ruta/privada/node-1.token "$HOME/vira-lab-node-1"

# Nodo 2, en la otra VM
chmod 600 /ruta/privada/node-2.token
VIRA_LAB_ISOLATED_DOCKER=1 ./scripts/lab/agent.sh node-2 10.99.0.1 10.99.0.3 /ruta/privada/node-2.token "$HOME/vira-lab-node-2"
```

El último argumento debe ser un directorio nuevo cuyo padre ya exista. El script conserva la identidad del nodo en ese directorio para poder reiniciarlo. Si encuentra contenedores gestionados, se detiene sin modificarlos: inspecciónalos manualmente y no compartas ese daemon. Cada nodo debe tener capacidad para al menos dos réplicas y el solapamiento temporal de una actualización.

En otra terminal del control plane:

```bash
LAB=/tmp/vira-lab.REEMPLAZAR
./scripts/lab/exercise.sh "$LAB"
```

El ejercicio espera ambos nodos, crea una app nginx única con dos réplicas y una marca **ficticia** en un archivo secreto, comprueba distribución, salud, ausencia del contenido en REST y HTTPS validando la CA local de Caddy. Actualiza la imagen y observa el rollout; genera carga HTTPS, comprueba que sube a al menos tres réplicas y que luego baja a dos. Después pide detener y reiniciar manualmente un agente para verificar failover y reconexión. Finalmente elimina únicamente la app creada y espera su borrado asíncrono. La observación periódica del rollout no prueba ausencia de interrupciones entre muestras.

La prueba completa puede tardar varios minutos: el failover espera unos 60 s y la bajada de escala al menos 180 s desde el último cambio. Una máquina sin capacidad o carga suficiente provocará un error, no un éxito simulado. Para una ejecución parcial usa `--skip-scaling` y/o `--skip-failover`; el script indica las fases omitidas. El failover completo requiere una terminal interactiva. Es **best effort**, no garantiza exclusión ante particiones y no equivale al comportamiento de producción de Kubernetes o Swarm.

Si una prueba falla, conserva la app e imprime su ID y slug para diagnóstico; revisa los logs de ambas terminales y la API. Si la creación falla antes de recibir respuesta, busca el slug indicado. Al terminar, detén los agentes con Ctrl+C y espera a que finalice su self-fencing; después detén el control plane con Ctrl+C. El script detiene solo su proceso y su contenedor Caddy. Los datos, credenciales, CA y binarios del laboratorio se conservan en `LAB`, y los datos de identidad en los nodos; elimínalos manualmente cuando ya no los necesites, tras verificar sus rutas. El TLS de este laboratorio usa una CA local, no prueba ACME público.

---

## Fase 3: Planificador Distribuido Multi-Nodo (`internal/master/scheduler`)
- [x] Implementar bucle reactivo disparado por canal `reconcileCh` (buffer `1`) y ticker cada `5s`.
- [x] Implementar Jobs, CronJobs y migraciones previas al rollout con estado persistente. Los Jobs independientes tienen secretos propios; las migraciones usan la imagen, configuración y secretos de la revisión. Si se pierde un nodo, la ejecución queda incierta hasta resolución manual. Los CronJobs encolan ejecuciones sin solaparlas y omiten los horarios perdidos mientras el control plane está detenido.
  - La API, el scheduler y el worker del agente están conectados; las migraciones se crean atómicamente con la revisión y bloquean el rollout. Los Jobs requieren gRPC con TLS y tokens individuales; las migraciones requieren planificación automática. SQLite usa `synchronous=FULL`. Véase [la guía local](docs/desarrollo-local.md) para probarlos y para las precauciones de resolución manual. Hay pruebas con runtime simulado y gRPC real; queda pendiente la validación con un daemon Docker dedicado.
- [x] **Failover best effort:** considerar nodos offline tras 15 s y reasignar tras 60 s, sujeto a capacidad y a las limitaciones de self-fencing anteriores.
- [x] **Filtering + Scoring:** filtrar nodos incompatibles o sin capacidad y distribuir réplicas entre nodos.

---

## Fase 4: Auto-Escalado Horizontal — HPA (`internal/master/autoscaler`)
- [x] Evaluar CPU válida de réplicas sanas cada 5 s, con límites y *cooldown* de 60 s de subida / 180 s de bajada.
- [x] Calcular la CPU de contenedores con diferencias entre muestras de Docker y señalar si la muestra es válida (`cpu_sample_valid`). La primera muestra, o una muestra con contadores inválidos, no debe usarse para escalar.

---

## Fase 5: Administración y tiempo real
- [x] Añadir apps, asignación manual de réplicas y secretos cifrados.
- [x] Configurar dominios en apps y publicar rutas a Traefik o Caddy.
- [ ] Implementar logs en vivo y sus comandos gRPC.
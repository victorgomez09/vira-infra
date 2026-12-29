# Control plane y agente en local

Este laboratorio es para Linux y un Docker daemon **dedicado**. El agente gestiona y puede eliminar todos los contenedores Docker con la etiqueta `paas.managed=true`, incluidos los creados por otro agente conectado al mismo daemon. No lo ejecutes contra un daemon compartido o de producción.

## Requisitos

- Go: la versión indicada en `go.mod`.
- Docker funcionando y accesible por el usuario que ejecutará el agente.
- `openssl`, `curl` y acceso a `/proc/sys/kernel/random/uuid`.
- Puertos locales 8080, 8081 y 50051 libres.

Ejecuta los comandos desde la raíz del repositorio. Este ejemplo desactiva la malla, el DNS interno y el proxy público; usa TLS y un token individual para el agente. No necesitas crear un usuario del dashboard.

## 1. Preparar configuración local

Desde la raíz, ejecuta una sola vez:

```bash
make setup-local
```

Se crean `control-plane.env` y `agent.env` con credenciales aleatorias diferentes y permisos `600`, y `.vira-local/` con la identidad persistente del nodo. El token del agente coincide con la entrada de `NODE_TOKENS` del control plane. Los ficheros están excluidos de Git; no compartas sus contenidos ni `.vira-local/tls/identity.json`.

El comando no sobrescribe ninguno de esos ficheros ni el directorio de datos. Conserva los tres entre reinicios para mantener la identidad, SQLite, la clave de secretos y la CA. Para un laboratorio nuevo, mueve los anteriores a otro lugar seguro antes de volver a ejecutar el comando. Las plantillas son `control-plane.env.example` y `agent.env.example`; sus marcadores no son credenciales válidas.

Cada proceso lee únicamente su fichero desde el directorio de trabajo. Si no existe `control-plane.env`, el control plane sigue admitiendo el `.env` anterior; el agente no lo lee. Las variables exportadas en la terminal prevalecen sobre los ficheros, incluso vacías: evita exportar el mismo `JOIN_TOKEN` para ambos procesos.
Las opciones del cliente Docker, `PRIVATE_REGISTRY` y `SHARED_STORAGE_ROOT` también pueden configurarse en `agent.env`. El valor predeterminado de `SHARED_STORAGE_ROOT` es `/var/lib/paas/shared-storage`, pero **no se crea ni se monta automáticamente**. Las apps o jobs con `volumes` requieren GlusterFS ya montado en esa ruta (o en la ruta absoluta configurada) en cada agente; crear solo el directorio no es suficiente. Para probar sin GlusterFS, omite `volumes`, siempre que la aplicación no necesite sus datos.

## 2. Iniciar el control plane

```bash
go run ./cmd/control-plane
```

Espera al mensaje `REST listening ...` y comprueba:

```bash
curl -i http://127.0.0.1:8080/healthz
```

Debe responder `204`. El control plane crea `.vira-local/tls/ca.crt`; el agente confía en esa CA.

## 3. Iniciar el agente

En otra terminal, desde la raíz y usando un daemon Docker dedicado:

```bash
go run ./cmd/agent
```

`WG_IP` es una dirección de laboratorio sin malla; no configura WireGuard. El agente prepara secretos en `/dev/shm/paas`. No ejecutes simultáneamente otro agente que comparta ese directorio o daemon Docker.

En otra terminal, comprueba el registro y los heartbeats:

```bash
API_TOKEN=$(grep '^API_TOKEN=' control-plane.env | cut -d= -f2-)
curl -sS -H "Authorization: Bearer $API_TOKEN" \
  http://127.0.0.1:8080/api/v1/nodes
```

El nodo debe aparecer como `online`. Si no aparece, revisa los logs, que la CA exista y que la identidad en `.vira-local/agent/node_id` coincida con la clave en `NODE_TOKENS`.

## 4. Probar la API

Importa la carpeta [`bruno`](../bruno) en Bruno, selecciona el entorno `Local` y configura sus variables, sin guardar credenciales reales en el repositorio. Ejecuta las peticiones individualmente: algunas crean, modifican o eliminan recursos; sustituir placements puede detener los existentes. La sección de dashboard usa otra dirección, cookies de sesión y cabecera `Origin`. El registro inicial solo funciona una vez, y las contraseñas deben tener al menos 12 caracteres. La prueba SSH requiere configurar una identidad y `known_hosts`; el despliegue desde fuente requiere un builder y un registry configurados. El endpoint de Traefik solo existe cuando ese proxy está configurado y usa su propio token.

### Actualizar una aplicación

`PUT /api/v1/apps/{app_id}` recibe la configuración completa, no una actualización parcial: incluye los campos obligatorios y conserva los valores opcionales que quieras mantener. Por defecto hay una réplica fija y HPA está desactivado; usa `replica_count` para cambiar la cantidad fija. Para activar HPA envía `autoscaling` con `target_cpu_percent` y `target_memory_percent`, sin `replica_count`; el mínimo predeterminado es 1 y el máximo 5. Consulta antes la app con `GET` y adapta su respuesta: elimina `app_id`, `config_version`, `deleting`, `autoscaling.desired_replicas`, las réplicas gestionadas y los metadatos de `secrets` de solo lectura; omite `replica_count` si activas HPA. Omitir `secrets` y `secret_changes` conserva los secretos existentes; para modificarlos utiliza `secret_changes` o reemplázalos con `secrets`.

El scheduler compara continuamente las réplicas asignadas con la cantidad deseada. Por ejemplo, al cambiar `replica_count` de 1 a 2 crea una segunda réplica si hay un nodo compatible con capacidad y no hay una migración pendiente. No es necesario forzar un despliegue para aplicar ese cambio: el PUT también activa la reconciliación. Al forzar un despliegue se conserva la cantidad deseada y se actualizan las réplicas a la nueva revisión.

Las peticiones Bruno `Actualizar aplicación` y `Actualizar aplicación desde fuente` muestran las dos alternativas excluyentes: `image` de Docker Hub o `build` (repositorio HTTPS, rama y ruta). No envíes `build.image`: lo genera el control plane usando `BUILD_REGISTRY`, que debe coincidir con el registry privado accesible por los agentes. En una actualización desde fuente, omite también la imagen activa y el destino generados que devuelve `GET`. Puedes usar `revision` en lugar de `branch`; omitir ambos usa la rama predeterminada. Para quitar la migración, envía `migration_command: []` u omítela. Se mantienen las restricciones existentes de cambio de transporte y ruta pública.

La actualización crea inmediatamente una nueva revisión y puede iniciar un rollout; si contiene `migration_command`, también encola una migración cuando ya hay imagen. Una aplicación nueva desde fuente espera a su primera construcción antes de arrancar réplicas o migraciones. `POST /api/v1/deployments` con `{"app_id":"ID"}` construye automáticamente si aún no existe imagen publicada; usa `{"app_id":"ID","build":true}` para forzar otra construcción. Si cambias la app mientras hay un despliegue pendiente, este puede fallar por conflicto de versión.

### Jobs independientes

Crea un Job y copia el `run_id` de la respuesta:

```bash
curl -sS -X POST http://127.0.0.1:8080/api/v1/job-runs \
  -H "Authorization: Bearer $API_TOKEN" -H 'Content-Type: application/json' \
  -d '{"image":"alpine:3","command":["sh","-c","echo terminado"],"cpu_millicores":100,"memory_bytes":67108864}'
```

Consulta su estado con `GET /api/v1/job-runs` o `GET /api/v1/job-runs/{run_id}`. Los estados son `queued`, `assigned`, `running`, `succeeded`, `failed` y `uncertain`. El comando sustituye el entrypoint de la imagen. Se necesitan recursos suficientes y un agente conectado que anuncie capacidad de Jobs y tenga token individual; de lo contrario, permanece en cola. El agente debe poder obtener la imagen.

Un Job puede incluir `env_vars`, `target_arch`, `volumes` y sus propios secretos, por ejemplo `"secrets":[{"filename":"key","mount_path":"/run/key","content_base64":"c2VjcmV0by1sb2NhbA=="}]`. Ese valor es solo un ejemplo público; usa contenido propio y no lo guardes en Bruno ni en el repositorio. Los secretos se cifran en SQLite y se montan como ficheros de solo lectura. Una ruta de secreto no puede coincidir exactamente con la de un volumen.

### CronJobs

```bash
curl -sS -X POST http://127.0.0.1:8080/api/v1/cron-jobs \
  -H "Authorization: Bearer $API_TOKEN" -H 'Content-Type: application/json' \
  -d '{"schedule":"* * * * *","image":"alpine:3","command":["echo","cron"],"cpu_millicores":100,"memory_bytes":67108864}'
```

Copia el `cron_id`; usa `GET /api/v1/cron-jobs/{cron_id}` para consultar la definición y `GET /api/v1/job-runs?cron_id={cron_id}` para sus ejecuciones. La expresión tiene cinco campos y se interpreta en UTC. Los horarios que ocurren mientras el control plane está en marcha se encolan sin solaparse; una ejecución incierta bloquea las siguientes. Al reiniciar se conservan las ejecuciones encoladas, pero se omiten los horarios transcurridos durante la parada. `DELETE /api/v1/cron-jobs/{cron_id}` detiene la programación futura sin borrar las ejecuciones ya encoladas.

### Migraciones antes del rollout

`migration_command` es opcional y se configura al crear o actualizar la app, no en la petición de despliegue. Está disponible para aplicaciones con planificación automática, tanto con réplicas fijas como con HPA; cada revisión con imagen que incluya el comando crea una migración con la imagen, variables, volúmenes y secretos de esa revisión. Esto incluye una revisión creada al modificar las réplicas mediante PUT. En una app nueva desde fuente, la migración espera a la revisión creada al publicar la primera imagen. La revisión y la migración se guardan en la misma transacción.

Consulta `GET /api/v1/job-runs` y busca `kind: "migration"`, `app_id` y `app_version`. No se crean nuevas réplicas ni avanza el rollout mientras alguna migración de esa revisión o una anterior no haya terminado correctamente. Una migración fallida o incierta requiere intervención manual; no se reintenta automáticamente.

### Resolución y recuperación

Si un nodo desaparece durante una ejecución, esta pasa a `uncertain` y no se reasigna. **Antes de resolverla, verifica el resultado y detén o aísla el nodo original** para impedir que siga ejecutándose. La resolución no detiene ni aísla procesos. Una vez comprobado, usa `POST /api/v1/job-runs/{run_id}/resolve` con `{"exit_code":0,"explanation":"resultado verificado","confirmed":true}`; usa otro código si el resultado fue fallido. También permite confirmar explícitamente como exitosa una migración `failed` tras corregirla o verificarla externamente; queda registrada la explicación y el código anterior.

El agente conserva el resultado del contenedor hasta que el control plane lo confirma y después limpia el contenedor y sus secretos. Los resultados resueltos manualmente no se limpian automáticamente: inspecciona el nodo original y limpia sus recursos de forma segura. Conserva SQLite, la clave de secretos y el directorio de datos del agente entre reinicios. No hay endpoint de logs ni reintentos automáticos; para repetir un Job independiente crea otro solo después de comprobar el anterior.

## 5. Detener y limpiar

Detén primero el agente con Ctrl+C y espera a que termine su self-fencing; después detén el control plane con Ctrl+C. El laboratorio conserva datos y credenciales en `.vira-local/`, `agent.env` y `control-plane.env`; elimínalos manualmente solo cuando ya no los necesites. No borres datos de Docker o `/dev/shm/paas` compartidos.

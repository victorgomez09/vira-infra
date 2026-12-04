## 1. Labels esenciales del Orquestador
Estas etiquetas permiten que el bucle de reconciliación sepa qué contenedores le pertenecen y a qué aplicación corresponden:

- ```paas.managed = "true"```
    - Para qué sirve: Es tu filtro principal. Al llamar a list_containers en bollard, pasas un filtro label=paas.managed=true. Así ignoras contenedores del sistema o lanzados manualmente con docker run.

- ```paas.app.id = "550e8400-e29b-41d4-a716-446655440000"```
    - Para qué sirve: Vincula el contenedor con el registro exacto en tu base de datos SQLite. Es vital para contar cuántas réplicas vivas tiene esa aplicación concreta.

- ```paas.app.name = "mi-api-pagos"```
    - Para qué sirve: Facilita la depuración humana al hacer docker ps y sirve como identificador legible para métricas y logs.

- ```paas.config.version = "4"```
    - Para qué sirve: Controla el Rolling Restart. Si la aplicación en SQLite está en config_version = 5 porque cambiaste una variable de entorno o la imagen, el reconciliador detecta al instante qué contenedores tienen la versión "4" para sustituirlos sin caída.

## 2. Labels para el Proxy Reverso y Health Checks
Si guardas los metadatos de red en el propio contenedor, tu proxy reverso en Rust (o incluso Traefik/Caddy si alguna vez los usas) puede descubrir cómo enrutar el tráfico leyendo directamente los eventos de Docker sin consultar SQLite en cada petición:

- ```paas.router.domain = "api.midominio.com"```
    - Para qué sirve: Indica al proxy reverso qué cabecera Host debe redirigir hacia este contenedor.

- ```paas.router.internal_port = "3000"```
    - Para qué sirve: El puerto interno en el que escucha la aplicación dentro del contenedor (útil si el contenedor expone varios puertos, como uno para HTTP y otro para métricas de Prometheus).

```paas.health.path = "/healthz"```
    - Para qué sirve: Ruta HTTP que tu worker de salud debe consultar antes de marcar el contenedor como apto para recibir tráfico.
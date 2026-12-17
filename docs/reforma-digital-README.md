# rtve-cli

[rtve-cli](https://github.com/AbrahamCete/rtve-cli), de AbrahamCete (MIT): consulta del catálogo público
de **RTVE** (`www.rtve.es/api`) desde la terminal o desde agentes MCP, con salida JSON estructurada y
códigos de salida estables. Incluye listado y detalle de vídeos (`videos`, `video`), descarga y
parseo de subtítulos multilingües WebVTT en español, inglés, gallego, catalán y euskera (`subtitles`),
catálogo y ficha de programas (`programs`, `program`), noticias (`news`), listado de cadenas y medios
(`channels`) y servidor MCP (`mcp`). Produce binarios autónomos de Go (`CGO_ENABLED=0`) sin
dependencias externas de Go para Linux, macOS y Windows (enlazado estático en Linux; bibliotecas
estándar del SO en macOS y Windows) con `time/tzdata` embebida; para usarlo en local, sigue su README.

No necesita cuenta ni clave de API y no guarda sesiones, cookies ni ficheros en la máquina. Solo lee
mediante peticiones HTTP `GET`: ninguna orden modifica nada. Tampoco instala servicios en segundo
plano ni abre navegadores, bloquea redirecciones que cambien de esquema, host o puerto, impide
peticiones SSRF en URLs de subtítulos fuera del origen permitido y de `/resources/vtt/*.vtt`, y nunca
intenta saltarse CAPTCHAs ni protecciones anti-bot.

`rtve mcp` sirve un servidor MCP por stdio con seis herramientas de solo lectura (`readOnlyHint: true`,
`destructiveHint: false`, `idempotentHint: true`, `openWorldHint: true`): `rtve_list_videos`,
`rtve_get_video`, `rtve_get_subtitles`, `rtve_list_programs`, `rtve_list_news` y `rtve_list_channels`.
Un agente lo arranca en local con `{"command": "rtve", "args": ["mcp"]}`.

## Límites y fuente de datos

- Usa los endpoints públicos JSON sin autenticación de RTVE en `https://www.rtve.es/api/`
  (`videos.json`, `videos/{id}.json`, `videos/{id}/subtitulos`, `programas.json`,
  `programas/{id}.json`, `programas/{id}/videos.json`, `noticias.json`, `cadenas.json` y
  `medios.json`) y la descarga en el mismo origen de pistas WebVTT bajo
  `https://www.rtve.es/resources/vtt/*.vtt`. `RTVE_BASE_URL` está restringido a `localhost` ASCII o
  IPs loopback (`127.0.0.1`, `[::1]`) sin credenciales, query, fragmento ni puerto vacío, únicamente
  para pruebas locales.
- **Paginación con `offset`**: los endpoints `videos.json` y `noticias.json` de RTVE limitan el
  parámetro `page>=3` devolviendo la página 2, mientras que `offset` avanza correctamente en todos los
  endpoints. La CLI traduce `--page` (base 1) y `--size` (1..60) a `offset=(page-1)*size` para paginar
  con fiabilidad y refleja el total devuelto por RTVE sin inventar cifras.
- **Filtrado transparente en cliente (`--filter`)**: los endpoints públicos de RTVE ignoran parámetros
  de búsqueda como `q` o `search` en servidor. `--filter` filtra de forma insensible a mayúsculas y
  tildes únicamente sobre la página descargada y lo indica explícitamente en la respuesta JSON
  (`filtered_client_side: true`, `filter_scope: "fetched_page"`) y en un aviso.
- **Subtítulos WebVTT sin invenciones**: cuando un vídeo no dispone de pistas en `/subtitulos` o no
  incluye el idioma solicitado, la CLI devuelve código `3` (`not_found`) e informa los idiomas
  disponibles sin fabricar transcripciones. Las pistas válidas se parsean a cues estructurados y texto
  plano limpio eliminando etiquetas WebVTT y entidades HTML.
- **Fechas en `Europe/Madrid`**: las fechas de RTVE (`dd-MM-yyyy HH:mm:ss`) se normalizan a RFC 3339
  en `Europe/Madrid` junto al valor bruto original, rechazando horas inexistentes de cambio de hora.
- **Protecciones de red**: todas las URLs de subtítulos se validan antes de realizar E/S contra la
  tupla exacta `(esquema, host, puerto)` del origen permitido y la ruta `/resources/vtt/*.vtt` (sin
  credenciales, query, fragmentos ni secuencias `..`). Ante errores `403` o `429` clasifica en
  cabeceras sin reintentar; ante `503` respeta `Retry-After` acotado (<= 5 s) y reintenta como máximo
  una vez ante fallos transitorios `5xx`/red, con límites de cuerpo descomprimido (16 MiB JSON / 8 MiB
  WebVTT).
- Los datos proceden de RTVE (`www.rtve.es`).

## Solapes

No se ha encontrado otro servidor MCP ni CLI de RTVE en `packages/` ni en `clis/`.

## Al mover `upstream/`

`upstream/` tiene `rtve-cli` en el último commit revisado. Lo que instala cada persona lo decide su
README, así que fusionar una PR que mueve `upstream/` no cambia nada para quien la usa. Al revisar
un bump de Dependabot, comprueba que `listTools()` y `handleToolCall()` en `internal/mcp/server.go`,
junto con los métodos, el host y `ValidateSubtitleURL()` en `internal/rtve/`, mantienen únicamente
consultas de solo lectura y protección frente a SSRF, y que `go.mod` sigue sin dependencias externas.

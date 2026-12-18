# Overstappen van het lenisko-image naar het image van deze fork

Voor wie rampardos nu draait als `ghcr.io/lenisko/rampardos:latest` en
wil overstappen op het image dat uit deze fork wordt gebouwd
(`ghcr.io/pjorritsma/rampardos`). Het voorbeeld is een opstelling met
BunkerWeb en Cloudflare ervoor, en Poracle op hetzelfde Docker-netwerk.

Alles hieronder beschrijft image **`90472a5`** (de stand van `develop`
op 14 december 2026). Zie [Bijwerken](#bijwerken) voor latere versies.

## Kort

- De overstap is één regel: `image:`. De mappen `Cache`, `Templates`,
  `TileServer` en `Markers` werken ongewijzigd.
- Vier gedragsverschillen vragen een regel in je compose: CORS, de
  renderlimiet, `/metrics` en marker-URL's naar interne hosts.
- Terugdraaien is dezelfde regel terugzetten.
- De mappen moeten van je `PUID:PGID` zijn, ook de submappen onder
  `Cache`. Zie [Vooraf: rechten op de mappen](#vooraf-rechten-op-de-mappen).
- Lokaal getest als niet-root gebruiker met een voorbeeld-dataset. Nog
  niet getest: echte data, stijlen en templates, en de keten met
  BunkerWeb en Poracle. Zie [Wat getest is](#wat-getest-is).

## Het image

| Tag | Wat het is |
|---|---|
| `ghcr.io/pjorritsma/rampardos:90472a5` | Vaste versie. Verandert nooit. |
| `ghcr.io/pjorritsma/rampardos:develop` | Schuift mee met elke push naar `develop`. |
| `ghcr.io/pjorritsma/rampardos:latest` | Bestaat niet. `latest` wordt alleen vanaf `master` gebouwd. |

- Elke push naar `develop` bouwt een image voor amd64 en arm64 en
  geeft het de tags `develop` en de korte commit-hash. Een push naar
  een andere branch draait alleen de tests; een image van zo'n branch
  bouw je met de hand (Actions → Build and Push Docker Image → Run
  workflow).
- Het package is publiek: `docker pull` werkt zonder `docker login`.
- Gebruik voor productie een vaste tag. Met `:develop` haalt een
  `docker compose pull` ongemerkt nieuwe wijzigingen binnen.

## Wat gelijk blijft

- **Mappen en volumes.** Dezelfde indeling: `TileServer/Styles`,
  `TileServer/Fonts`, `TileServer/Datasets`, `Templates`, `Markers`,
  `Cache`.
- **URL's.** `/tile/{style}/{z}/{x}/{y}/{scale}/{format}`, `/staticmap`,
  `/multistaticmap` en de `pregenerated`-routes zijn ongewijzigd.
  Poracle hoeft niet aangepast te worden.
- **Tegels.** Nog steeds 512 px, met dezelfde zoomconventie en dezelfde
  bestandsnamen in `Cache/Tile`. De bestaande cache blijft bruikbaar.
- **Bestaande variabelen.** Alle cache-, preview- en admin-variabelen
  uit je huidige compose werken zoals voorheen.

## Wat anders is

| Onderwerp | lenisko `latest` | Dit image | Wat je moet doen |
|---|---|---|---|
| Renderer | Node-workers met Xvfb | In het Go-proces zelf, zonder Node of Xvfb | Niets. |
| CORS | Geen | Zet standaard `Access-Control-Allow-Origin: *` op `/tile`, TileJSON en `/styles` | Zet het op één plek, zie [CORS](#cors). |
| Renderlimiet | Geen | Per IP op `/staticmap` en `/multistaticmap`: 60 renders per minuut, burst 20, daarna een 429 | Zie [Renderlimiet](#renderlimiet). |
| `/metrics` | Open | Dicht (404) zonder `METRICS_TOKEN` | Alleen bij Prometheus: token zetten en als bearer token meesturen. |
| Marker-URL's | Alles toegestaan | Privé-, loopback- en link-local-adressen worden geweigerd | Alleen bij markers van een interne host: hostnaam in `ASSET_ALLOWED_HOSTS`. |
| Admin-login | Browserpop-up (Basic auth) | Inlogformulier op `/admin/login`, sessie van 12 uur | Niets. Basic auth werkt nog voor scripts. Een herstart logt iedereen uit. |
| Invoer op `/tile` | Niet gecontroleerd | Scale boven 4, zoom buiten 0–22, x/y buiten het raster en onbekende formaten geven een 400 | Niets, tenzij een client zulke verzoeken stuurt. |
| Geheugen | — | Het image zet `GOMEMLIMIT=1GiB` en `MALLOC_ARENA_MAX=64` | Niets. Verhoog `GOMEMLIMIT` alleen als je de cache-budgetten flink verhoogt. |
| Vervallen variabelen | `RENDERER_WORKER_LIFETIME`, `RENDERER_BACKEND`, `RENDERER_NODE_BINARY`, `RENDERER_WORKER_SCRIPT` | Worden genegeerd | Mag je uit je compose halen. |

Nieuw en zonder actie bruikbaar: TileJSON op `/tile/{style}.json`,
`?tileSize=256` op `/tile` voor 256-px clients (Leaflet, OpenLayers), en
in het dashboard een kaart, een tile-cachepagina en seeding.

### CORS

BunkerWeb zet de CORS-header al (`bunkerweb.USE_CORS`). Dit image zet
hem standaard ook. Of BunkerWeb de header van de backend vervangt of er
een tweede naast zet, is niet nagegaan; een dubbele header
(`*, *`) weigert de browser. Zet CORS daarom op één plek:

- **BunkerWeb houdt het** (aanbevolen bij een bestaande, werkende
  opstelling): `CORS_ALLOWED_ORIGINS: "off"` in rampardos.
- **Rampardos doet het**: `bunkerweb.USE_CORS: "no"` en
  `CORS_ALLOWED_ORIGINS` op `*` of een lijst met origins.

Draai je zonder BunkerWeb en heb je juist een CORS-fout, zie dan
[cors-eigen-image-uitrollen.md](cors-eigen-image-uitrollen.md).

### Renderlimiet

De limiet telt per IP-adres, en alleen renders die echt gedraaid
hebben: een cache-hit of een 304 kost niets.

- Poracle bereikt rampardos via het Docker-netwerk en is dus één
  IP-adres. Vrijwel elk verzoek van Poracle is een echte render, dus bij
  drukte loopt het tegen de 60 per minuut aan en krijgt het 429's.
- `RENDER_RATE_PER_MINUTE: "0"` zet de limiet uit. Dat is in deze
  opstelling de eenvoudigste keuze, omdat BunkerWeb alleen `/tile/` en
  `/staticmap/pregenerated/` naar buiten doorgeeft.
- Let op de gepubliceerde poort (`9002:9000`). Die geeft toegang tot
  alles, ook `/staticmap` en `/admin`. Met de limiet uit is er geen rem
  op wie die poort bereikt. Is de poort van buiten bereikbaar, bind hem
  dan aan `127.0.0.1` (`"127.0.0.1:9002:9000"`), of laat de limiet aan
  met een hogere waarde.

## De compose

Vervang `tiles.example.com` en het e-mailadres door je eigen waarden.
Ten opzichte van de oude compose zijn alleen de `image:`-regel en de
vier variabelen onder "Nieuw" anders.

```yaml
services:
  rampardos:
    container_name: rampardos
    # Vaste versie van develop. Bijwerken = deze tag aanpassen.
    image: ghcr.io/pjorritsma/rampardos:90472a5
    networks:
      bw-services:
        aliases:
          - rampardos
      map-network:
        aliases:
          - tileserver-cache
          - rampardos
    ports:
      - "9002:9000"
    restart: unless-stopped
    user: "${PUID}:${PGID}"
    volumes:
      - ./Cache:/app/Cache
      - ./Templates:/app/Templates
      - ./TileServer:/app/TileServer
      - ./Markers:/app/Markers
    environment:
      HOSTNAME: "0.0.0.0"
      PORT: "9000"
      ADMIN_USERNAME: ${ADMIN_USERNAME}
      ADMIN_PASSWORD: ${ADMIN_PASSWORD}

      PREVIEW_LATITUDE: ${PREVIEW_LATITUDE}
      PREVIEW_LONGITUDE: ${PREVIEW_LONGITUDE}

      TILE_CACHE_MAX_AGE_MINUTES: "43200"
      TILE_CACHE_DELAY_SECONDS: ${TILE_CACHE_DELAY_SECONDS:-3600}

      STATIC_CACHE_MAX_AGE_MINUTES: ${STATIC_CACHE_MAX_AGE_MINUTES:-10080}
      STATIC_CACHE_DELAY_SECONDS: ${STATIC_CACHE_DELAY_SECONDS:-3600}

      STATIC_MULTI_CACHE_MAX_AGE_MINUTES: ${STATIC_MULTI_CACHE_MAX_AGE_MINUTES:-60}
      STATIC_MULTI_CACHE_DELAY_SECONDS: ${STATIC_MULTI_CACHE_DELAY_SECONDS:-900}

      MARKER_CACHE_MAX_AGE_MINUTES: ${MARKER_CACHE_MAX_AGE_MINUTES:-1440}
      MARKER_CACHE_DELAY_SECONDS: ${MARKER_CACHE_DELAY_SECONDS:-3600}

      # --- Nieuw ---

      # CORS uit: BunkerWeb zet de header al (zie labels). Twee keer geeft
      # een dubbele header, en die weigert de browser.
      CORS_ALLOWED_ORIGINS: "off"

      # Limiet per IP op /staticmap en /multistaticmap. Poracle komt via
      # map-network vanaf één IP; 0 = uit. Zet in .env een getal om hem
      # aan te zetten.
      RENDER_RATE_PER_MINUTE: ${RENDER_RATE_PER_MINUTE:-0}

      # Leeg = /metrics is dicht (404). Alleen invullen bij Prometheus.
      METRICS_TOKEN: ${METRICS_TOKEN:-}

      # Hostnamen (komma's) van interne hosts waar markers vandaan mogen
      # komen. Leeg = alleen publieke adressen.
      ASSET_ALLOWED_HOSTS: ${ASSET_ALLOWED_HOSTS:-}
    labels:
      bunkerweb.SERVER_NAME: "tiles.example.com"
      bunkerweb.USE_REVERSE_PROXY: "yes"

      bunkerweb.REVERSE_PROXY_URL_1: "/tile/"
      bunkerweb.REVERSE_PROXY_HOST_1: "http://rampardos:9000"

      bunkerweb.REVERSE_PROXY_URL_2: "/staticmap/pregenerated/"
      bunkerweb.REVERSE_PROXY_HOST_2: "http://rampardos:9000"

      # HTTPS
      bunkerweb.AUTO_LETS_ENCRYPT: "yes"
      bunkerweb.EMAIL_LETS_ENCRYPT: "admin@example.com"

      bunkerweb.USE_CORS: "yes"
      bunkerweb.CORS_ALLOW_ORIGIN: "*"

      # Tiles: geen verzoeklimiet; Cloudflare-cache en rampardos vangen de last op
      bunkerweb.USE_LIMIT_REQ: "no"
      bunkerweb.LIMIT_REQ_URL: "^/tile/"
      bunkerweb.LIMIT_REQ_RATE: "80r/s"

      # Cloudflare verbindt met HTTP/1.1, dus 10 is te krap
      bunkerweb.USE_LIMIT_CONN: "yes"
      bunkerweb.LIMIT_CONN_MAX_HTTP1: "100"
      bunkerweb.LIMIT_CONN_MAX_HTTP2: "100"
      bunkerweb.LIMIT_CONN_MAX_HTTP3: "100"

      # Echt IP van de bezoeker via Cloudflare
      bunkerweb.USE_REAL_IP: "yes"
      bunkerweb.REAL_IP_HEADER: "CF-Connecting-IP"
      bunkerweb.REAL_IP_FROM_URLS: "https://www.cloudflare.com/ips-v4/ https://www.cloudflare.com/ips-v6/"

      # Misbruik tijdelijk bannen
      bunkerweb.USE_BAD_BEHAVIOR: "no"
      bunkerweb.BAD_BEHAVIOR_STATUS_CODES: "400 401 403 404 405 429 444"
      bunkerweb.BAD_BEHAVIOR_THRESHOLD: "50"
      bunkerweb.BAD_BEHAVIOR_COUNT_TIME: "60"
      bunkerweb.BAD_BEHAVIOR_BAN_TIME: "900"

      # Basis blacklist/bot bescherming
      bunkerweb.USE_BLACKLIST: "yes"
networks:
  bw-services:
    external: true
  map-network:
    external: true
```

### `.env`

Bestaande regels blijven staan. De nieuwe variabelen hebben een
standaardwaarde; vul ze alleen in als het van toepassing is:

```env
# Alleen bij Prometheus
METRICS_TOKEN=een-lang-willekeurig-token

# Alleen bij markers van een interne host of container
ASSET_ALLOWED_HOSTS=iconen.intern.example.com

# Alleen als je de renderlimiet aan wilt (renders per minuut per IP)
RENDER_RATE_PER_MINUTE=600
RENDER_RATE_BURST=100
```

`RENDER_RATE_BURST` bereikt de container alleen als je er ook een regel
voor onder `environment:` zet.

## Vooraf: rechten op de mappen

De container draait als `PUID:PGID` en moet in `Cache` en `TileServer`
kunnen schrijven. Controleer dat vóór de overstap:

```bash
ls -ln Cache TileServer TileServer/Styles TileServer/Datasets
```

De eerste twee getallen per regel zijn eigenaar en groep; die moeten
gelijk zijn aan `PUID` en `PGID` uit je `.env`. Let vooral op de
submappen onder `Cache` (`Tile`, `Static`, `StaticMulti`, `Marker`,
`Regeneratable`). Zijn die van root (`0 0`), dan start de server wel,
maar geeft elke nieuwe tile een 500 en mislukt `pregenerate`, met
`permission denied` in de log.

Herstellen, met je eigen waarden voor `PUID:PGID`:

```bash
sudo chown -R 1000:1000 Cache TileServer Templates Markers
```

Een lege `Cache`-map is geen probleem: de server maakt de submappen
zelf aan.

## Uitrollen

```bash
docker compose pull
docker compose up -d --force-recreate rampardos
docker compose logs -f rampardos
```

Een gewone `restart` leest de gewijzigde compose en `.env` niet opnieuw
in.

## Controleren

Vervang `<stijl>` door een van je stijl-ID's (te zien op `/styles`).

**1. Start hij goed?** Kijk in de logs naar:

- `Renderer canary passed` (de renderer heeft bij het opstarten één
  kaart kunnen maken);
- `permission denied` bij het schrijven naar `Cache` of `TileServer`
  (zie [Vooraf: rechten op de mappen](#vooraf-rechten-op-de-mappen));
- `Render rate limiting disabled` (verwacht, met de limiet op 0);
- `/metrics is closed` (verwacht zonder `METRICS_TOKEN`).

**2. Rendert hij?** Direct op de backend, zonder BunkerWeb:

```bash
curl -s http://127.0.0.1:9002/styles
curl -s -o /tmp/tile.png -w '%{http_code} %{content_type}\n' \
  http://127.0.0.1:9002/tile/<stijl>/12/2102/1335/1/png
```

Verwacht: `200 image/png`. Open ook `http://<server>:9002/admin` en
bekijk een stijl in de preview.

**3. Precies één CORS-header?** Via de publieke URL:

```bash
curl -s -D - -o /dev/null -H "Origin: https://example.com" \
  https://tiles.example.com/tile/<stijl>/12/2102/1335/1/png \
  | grep -i access-control-allow-origin
```

Verwacht: één regel. Twee regels, of `*, *`, betekent dat zowel
BunkerWeb als rampardos de header zet.

**4. Werkt Poracle?** Laat een melding met kaart versturen en kijk of
de afbeelding aankomt. In de logs van rampardos mag geen
`Render rate limit exceeded` staan, en in die van Poracle geen 429.

**5. Markers.** Ontbreken iconen op een kaart, dan verwijst de template
naar een adres dat nu geweigerd wordt. Zet de hostnaam in
`ASSET_ALLOWED_HOSTS`. Een IP-adres in de URL kan niet worden
vrijgesteld; gebruik een hostnaam.

## Cache na de overstap

De renderer is een andere, dus labels kunnen net anders vallen dan in
tegels van de oude versie. Functioneel maakt het niet uit. Wil je geen
oude en nieuwe tegels door elkaar zien:

- leeg `Cache/Tile` (of gebruik de tile-cachepagina in het dashboard);
- purge `/tile/*` in Cloudflare.

## Proefdraaien naast de oude container

Kan, maar **niet op dezelfde `TileServer`-map**. Beide versies schrijven
hun eigen `style.prepared.json` in `TileServer/Styles/<stijl>/`, en die
verschillen van inhoud. Gebruik een kopie:

```bash
cp -a TileServer TileServer-test
mkdir -p Cache-test
```

Start daarmee een tweede service met een andere `container_name`, een
andere hostpoort, `./TileServer-test` en `./Cache-test` als volumes, en
zonder de BunkerWeb-labels en netwerk-aliassen.

## Terugdraaien

Zet de `image:`-regel terug op `ghcr.io/lenisko/rampardos:latest` en
draai:

```bash
docker compose pull
docker compose up -d --force-recreate rampardos
```

De vier nieuwe variabelen negeert het oude image. De data in de volumes
blijft staan en is voor beide versies leesbaar.

## Bijwerken

- **Naar een nieuwere versie van deze fork**: zet de tag op de nieuwe
  commit-hash en draai de twee commando's onder [Uitrollen](#uitrollen).
  De beschikbare tags staan op
  `https://github.com/pjorritsma/rampardos/pkgs/container/rampardos`.
- **Lees bij elke nieuwe versie de tabel "Configuration" in de
  README.** Standaardwaarden kunnen wijzigen. In de maak, en nog in geen
  image: een instelling die clients op privé-adressen (zoals Poracle op
  het Docker-netwerk) vrijstelt van de renderlimiet, en een lijst met
  vertrouwde proxy's voor het bepalen van het client-adres. Zodra dat in
  een image zit, is `RENDER_RATE_PER_MINUTE: "0"` hierboven niet meer
  nodig.
- **Wijzigingen van lenisko komen niet vanzelf binnen.** Die moeten
  eerst in `develop` van deze fork gemerged en gebouwd worden.

## Wat getest is

Image `90472a5` is op 18 december 2026 lokaal gestart als gebruiker
`1000:1000`, met de vier nieuwe variabelen uit de compose hierboven, de
meegeleverde stijl `klokantech-basic` en een openbare voorbeeld-dataset
(Zürich). De mappen waren van gebruiker 1000, `Cache` was leeg.

| Onderdeel | Uitslag |
|---|---|
| Starten als niet-root, renderer-zelftest bij opstart | Geslaagd |
| Dataset uploaden en activeren via het dashboard-API | Geslaagd; bestand en symlink zijn van gebruiker 1000 |
| Tile van 512 px op scale 1 en 2, en `?tileSize=256` | 200, juiste afmetingen, weggeschreven in `Cache/Tile` |
| Tweede verzoek voor dezelfde tile | Uit de cache |
| Staticmap op scale 1 en 2 | 200, kaart met labels klopt |
| Staticmap met `pregenerate=true`, daarna ophalen | Geslaagd; bestand in `Cache/Static` |
| Lege `Cache`-map | Submappen worden zelf aangemaakt |
| Scale 9 op `/tile`; `/metrics` zonder token | 400 en 404, zoals bedoeld |
| `CORS_ALLOWED_ORIGINS=off` | Geen CORS-header |
| Dashboard zonder login en met login | Doorverwijzing naar het inlogformulier; 200 |

De log bevatte geen fouten. Het geheugengebruik na deze verzoeken was
ongeveer 350 MB.

Met submappen onder `Cache` die van root waren, gaven tiles een 500 en
mislukte `pregenerate`. Vandaar de controle onder
[Vooraf: rechten op de mappen](#vooraf-rechten-op-de-mappen).

## Open punten

- Het image is nog nergens uitgerold. Met echte datasets, stijlen en
  templates is het niet geprobeerd.
- Markers ophalen, Poracle zelf, en BunkerWeb met Cloudflare ervoor zijn
  niet getest.
- Of BunkerWeb een CORS-header van de backend vervangt of verdubbelt, is
  niet nagegaan. Daarom staat CORS in rampardos uit.

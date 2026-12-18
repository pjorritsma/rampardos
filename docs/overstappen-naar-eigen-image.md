# Overstappen van het lenisko-image naar het image van deze fork

Voor wie rampardos nu draait als `ghcr.io/lenisko/rampardos:latest` en
wil overstappen op het image dat uit deze fork wordt gebouwd
(`ghcr.io/pjorritsma/rampardos`). Het voorbeeld is een opstelling met
BunkerWeb en Cloudflare ervoor, en Poracle op hetzelfde Docker-netwerk.

Alles hieronder beschrijft image **`05473d1`** (de stand van `develop`
op 18 december 2026). Zie [Bijwerken](#bijwerken) voor latere versies.

## Kort

- De overstap is één regel: `image:`. De mappen `Cache`, `Templates`,
  `TileServer` en `Markers` werken ongewijzigd.
- Drie gedragsverschillen vragen een regel in je compose: CORS,
  `/metrics` en marker-URL's naar interne hosts.
- Nieuw zijn limieten per client op renders en tiles. Poracle op het
  Docker-netwerk valt er standaard buiten. Controleer na de uitrol wel
  of rampardos het adres van je bezoekers goed ziet, zie
  [Limieten en client-adressen](#limieten-en-client-adressen).
- Terugdraaien is dezelfde regel terugzetten.
- De mappen moeten van je `PUID:PGID` zijn, ook de submappen onder
  `Cache`. Zie [Vooraf: rechten op de mappen](#vooraf-rechten-op-de-mappen).
- Lokaal getest als niet-root gebruiker met een voorbeeld-dataset. Nog
  niet getest: echte data, stijlen en templates, en de keten met
  BunkerWeb en Poracle. Zie [Wat getest is](#wat-getest-is).

## Het image

| Tag | Wat het is |
|---|---|
| `ghcr.io/pjorritsma/rampardos:05473d1` | Vaste versie. Verandert nooit. |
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
| Renderlimiet | Geen | Per client op `/staticmap` en `/multistaticmap`: 60 renders per minuut, burst 20, daarna een 429. Clients op privé-adressen zijn vrijgesteld | Niets voor Poracle op het Docker-netwerk. Zie [Limieten en client-adressen](#limieten-en-client-adressen). |
| Tile-limiet | Geen | Per client op `/tile`: 600 tiles per minuut, burst 200, daarna een 429. Zelfde vrijstelling | Na de uitrol het client-adres controleren, zie dezelfde paragraaf. |
| Client-adres | Uit `X-Forwarded-For`, `X-Real-IP` of `True-Client-IP`, van wie dan ook | Alleen uit `X-Forwarded-For`, en alleen van een proxy in `TRUSTED_PROXIES` (standaard loopback en privé-adressen) | Meestal niets, zie dezelfde paragraaf. |
| `/metrics` | Open | Dicht (404) zonder `METRICS_TOKEN` | Alleen bij Prometheus: token zetten en als bearer token meesturen. |
| Marker-URL's | Alles toegestaan | Adressen die niet publiek bereikbaar zijn (privé, loopback, link-local en dergelijke) worden geweigerd. Een marker is hooguit 16 MiB en 4096×4096 pixels | Alleen bij markers van een interne host: hostnaam in `ASSET_ALLOWED_HOSTS`. |
| Externe stijlen | Alles toegestaan | De tile-server uit de URL van de stijl blijft bereikbaar, ook op een intern adres | Niets. |
| Admin-login | Browserpop-up (Basic auth) | Inlogformulier op `/admin/login`, sessie van 12 uur | Niets. Basic auth werkt nog voor scripts. Een herstart logt iedereen uit. |
| Invoer op `/tile` | Niet gecontroleerd | Scale boven 4, zoom buiten 0–22, x/y buiten het raster en onbekende formaten geven een 400 | Niets, tenzij een client zulke verzoeken stuurt. |
| Geheugen | — | Het image zet `GOMEMLIMIT=1GiB` en `MALLOC_ARENA_MAX=64` | Niets. Verhoog `GOMEMLIMIT` alleen als je de cache-budgetten flink verhoogt. |
| Vervallen variabelen | `RENDERER_WORKER_LIFETIME`, `RENDERER_BACKEND`, `RENDERER_NODE_BINARY`, `RENDERER_WORKER_SCRIPT`, `HTTP_TIMEOUT_SECONDS` | Worden genegeerd | Mag je uit je compose halen. |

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

### Limieten en client-adressen

Er zijn twee limieten, elk met een eigen budget per client:

| Limiet | Routes | Standaard | Uitzetten |
|---|---|---|---|
| Render | `/staticmap`, `/multistaticmap` | 60 per minuut, burst 20 | `RENDER_RATE_PER_MINUTE=0` |
| Tile | `/tile/...` | 600 per minuut, burst 200 | `TILE_RATE_PER_MINUTE=0` |

- **Alleen echt werk telt.** Een tile of kaart uit de cache, een 304 en
  een geweigerde parameter kosten niets. Het ophalen van een
  `pregenerated`-afbeelding ook niet.
- **De burst is ook het aantal gelijktijdige verzoeken** dat één client
  open mag hebben.
- **Een client is een IPv4-adres of een IPv6-/64.** Daarboven volgt een
  429 met een `Retry-After`-header.
- **Privé-adressen zijn vrijgesteld** (`RENDER_RATE_EXEMPT`, standaard
  loopback en de privé-reeksen). Poracle bereikt rampardos via het
  Docker-netwerk en valt daar dus onder: het wordt niet beperkt en je
  hoeft er niets voor in te stellen. Bereikt je Poracle de server vanaf
  een publiek adres, zet dat adres dan in `RENDER_RATE_EXEMPT`.

**Welk adres ziet rampardos?** Een verzoek dat via BunkerWeb
binnenkomt, heeft als afzender het adres van BunkerWeb. Dat is een
privé-adres en staat dus standaard in `TRUSTED_PROXIES`; rampardos
leest dan het adres van de bezoeker uit `X-Forwarded-For`, van rechts
naar links, tot het eerste adres dat zelf geen vertrouwde proxy is.

Met `bunkerweb.USE_REAL_IP` en `CF-Connecting-IP` hoort BunkerWeb het
echte bezoekersadres achteraan die header te zetten, en dan werkt de
standaard. Of het dat in jouw opstelling doet, is niet nagegaan:
controleer het na de uitrol (zie [Controleren](#controleren), stap 5).
Er zijn drie mogelijke uitkomsten:

| `remote=` in de log is | Betekenis | Wat te doen |
|---|---|---|
| het adres van de bezoeker | Goed. Elke bezoeker heeft een eigen budget. | Niets. |
| een adres van Cloudflare | Alle bezoekers achter dezelfde Cloudflare-server delen één budget en krijgen bij drukte 429's. | Voeg de Cloudflare-reeksen toe aan `TRUSTED_PROXIES`. |
| een privé-adres (BunkerWeb) | BunkerWeb stuurt geen `X-Forwarded-For`. Alle bezoekers zijn vrijgesteld; de limiet doet niets. | Geen haast. Laat BunkerWeb de header zetten als je de limiet wilt. |

`TRUSTED_PROXIES` invullen vervangt de standaard, dus neem de
privé-reeksen mee en zet de reeksen van
`https://www.cloudflare.com/ips/` erachter:

```env
TRUSTED_PROXIES=127.0.0.0/8,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,fc00::/7,<cloudflare-reeksen>
```

Een typfout in deze lijst of in `RENDER_RATE_EXEMPT` stopt de server
bij het opstarten, met `Invalid TRUSTED_PROXIES` of
`Invalid RENDER_RATE_EXEMPT` in de log.

**De gepubliceerde poort (`9002:9000`).** Die geeft toegang tot alles,
ook `/staticmap` en `/admin`. Wie de poort vanaf internet bereikt, valt
onder de limieten; wie vanaf de server zelf of het lokale netwerk komt,
is vrijgesteld. Heb je de poort alleen lokaal nodig, bind hem dan aan
`127.0.0.1` (`"127.0.0.1:9002:9000"`).

## De compose

Vervang `tiles.example.com` en het e-mailadres door je eigen waarden.
Ten opzichte van de oude compose zijn alleen de `image:`-regel en de
variabelen onder "Nieuw" anders.

```yaml
services:
  rampardos:
    container_name: rampardos
    # Vaste versie van develop. Bijwerken = deze tag aanpassen.
    image: ghcr.io/pjorritsma/rampardos:05473d1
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

      # Limieten per client; 0 = uit. Clients op privé-adressen (Poracle
      # via map-network) zijn standaard vrijgesteld.
      RENDER_RATE_PER_MINUTE: ${RENDER_RATE_PER_MINUTE:-60}
      TILE_RATE_PER_MINUTE: ${TILE_RATE_PER_MINUTE:-600}

      # Leeg = de standaard: loopback en privé-adressen.
      TRUSTED_PROXIES: ${TRUSTED_PROXIES:-}
      RENDER_RATE_EXEMPT: ${RENDER_RATE_EXEMPT:-}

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
# Alleen bij Prometheus. Maak hem lang en willekeurig:
#   openssl rand -hex 32
METRICS_TOKEN=

# Alleen bij markers van een interne host of container
ASSET_ALLOWED_HOSTS=iconen.intern.example.com

# Alleen als de standaard niet past (per minuut per client; 0 = uit)
RENDER_RATE_PER_MINUTE=60
TILE_RATE_PER_MINUTE=600

# Alleen als de log een verkeerd client-adres laat zien
TRUSTED_PROXIES=
RENDER_RATE_EXEMPT=
```

Pogingen om het metrics-token te raden worden niet beperkt; de server
waarschuwt bij het opstarten als het korter is dan 24 tekens.
`RENDER_RATE_BURST` en `TILE_RATE_BURST` bereiken de container alleen
als je er ook een regel voor onder `environment:` zet.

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
- `Render rate limiting enabled` en `Tile rate limiting enabled`, met
  de vrijgestelde netwerken erachter;
- `X-Forwarded-For is believed from these networks only`, met de
  vertrouwde proxy's;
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

**5. Klopt het client-adres?** Open de kaart in een browser, vanaf een
verbinding buiten je eigen netwerk, en bekijk de laatste tile-verzoeken:

```bash
docker compose logs --since 5m rampardos | grep 'path=/tile/' | tail -5
```

Elke regel heeft `remote=` (het adres waar rampardos de limiet op
telt) en, als de proxy ze doorgeeft, `x_forwarded_for=` en
`cf_connecting_ip=`. Goed is: `remote=` is gelijk aan
`cf_connecting_ip=`, je eigen publieke adres. Is het een adres van
Cloudflare of een privé-adres, zie dan de tabel onder
[Limieten en client-adressen](#limieten-en-client-adressen). Kijk ook
of `Tile rate limit exceeded` in de log voorkomt, en voor welk adres.

Twijfel je en krijgen bezoekers 429's op tiles, zet dan tijdelijk
`TILE_RATE_PER_MINUTE=0` in `.env` en herstart.

**6. Markers.** Ontbreken iconen op een kaart, dan verwijst de template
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

De nieuwe variabelen negeert het oude image. De data in de volumes
blijft staan en is voor beide versies leesbaar.

## Bijwerken

- **Naar een nieuwere versie van deze fork**: zet de tag op de nieuwe
  commit-hash en draai de twee commando's onder [Uitrollen](#uitrollen).
  De beschikbare tags staan op
  `https://github.com/pjorritsma/rampardos/pkgs/container/rampardos`.
- **Lees bij elke nieuwe versie de tabel "Configuration" in de
  README.** Standaardwaarden kunnen wijzigen: tussen `90472a5` en
  `05473d1` kwamen de vrijstelling voor privé-adressen, de tile-limiet
  en `TRUSTED_PROXIES` erbij.
- **Kom je van `90472a5`** met `RENDER_RATE_PER_MINUTE: "0"` in je
  compose: die regel kan terug naar de standaard, want Poracle is nu
  vrijgesteld. Loop daarna stap 5 onder [Controleren](#controleren) na.
- **Wijzigingen van lenisko komen niet vanzelf binnen.** Die moeten
  eerst in `develop` van deze fork gemerged en gebouwd worden.

## Wat getest is

Image `05473d1` is op 18 december 2026 lokaal gestart als gebruiker
`1000:1000`, met de nieuwe variabelen uit de compose hierboven op hun
standaardwaarde, de meegeleverde stijl `klokantech-basic` en een
openbare voorbeeld-dataset (Zürich). De mappen waren van gebruiker
1000, `Cache` was leeg. Dezelfde test slaagde eerder die dag op
`90472a5`.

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
| 30 verschillende staticmaps achter elkaar vanaf een privé-adres | Alle 30 een 200: vrijgesteld |
| Dezelfde 30 met `X-Forwarded-For` van een publiek adres, via een vertrouwde proxy | 23 keer 200, daarna 429, met `Render rate limit exceeded` voor dat adres in de log |
| `pregenerated` ophalen door een ander publiek adres | 200 |
| `X-Forwarded-For: bezoeker, bezoeker` (BunkerWeb met het echte adres achteraan) | `remote=` is de bezoeker |
| `X-Forwarded-For: bezoeker, ander publiek adres` (proxy zet het adres van een CDN achteraan) | `remote=` is dat andere adres |

De log bevatte geen fouten. Het geheugengebruik na deze verzoeken was
200 tot 350 MB.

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
- Welk adres BunkerWeb achteraan `X-Forwarded-For` zet, is niet
  nagegaan. Daarom staat de controle van het client-adres in de
  stappen.
- De tile-limiet is niet tot aan de 429 getest; de renderlimiet wel, en
  beide gebruiken dezelfde code.

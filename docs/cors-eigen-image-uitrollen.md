# CORS-fout bij tiles: eigen image uitrollen

Voor wie een kaartclient (MapLibre GL, OpenLayers WebGL) op een andere
domeinnaam heeft dan rampardos, bijvoorbeeld de kaart op
`https://beta.pogoscanner.nl` en de tiles op
`https://eventmap.pogoscanner.nl`.

## Het probleem

De browser meldt:

```
Origin https://beta.pogoscanner.nl is not allowed by Access-Control-Allow-Origin. Status code: 200
Fetch API cannot load https://eventmap.pogoscanner.nl/tile/osm-bright/12/2102/1335/2/png due to access control checks.
AJAXError: Failed to fetch (0): https://eventmap.pogoscanner.nl/tile/dark-matter/12/2105/1337/2/png
```

De server antwoordt wel (`200`, de PNG komt aan), maar zonder
`Access-Control-Allow-Origin`. De browser gooit de tile daarom weg.

### Oorzaak

De draaiende server is het image `ghcr.io/lenisko/rampardos:latest`. Daar
zit geen CORS-ondersteuning in. De CORS-middleware (commit `38a3d24`)
staat alleen in deze fork (`pjorritsma/rampardos`, branches `develop` en
`fix/security-hardening`). Een `docker compose pull` haalt dat image
steeds opnieuw op en lost het dus niet op.

### Hoe zit het met de 405?

Een directe test op de backend (poort 9050, zonder Apache en Cloudflare):

```
curl -si -X OPTIONS -H "Origin: https://beta.pogoscanner.nl" \
  -H "Access-Control-Request-Method: GET" \
  http://127.0.0.1:9050/tile/osm-bright/12/2102/1335/2/png
HTTP/1.1 405 Method Not Allowed
Allow: GET
```

Dit is een tweede symptoom van dezelfde oorzaak, niet de oorzaak zelf:

- De oude build kent alleen `GET` op `/tile/...`. Een `OPTIONS` (de
  "preflight" van de browser) krijgt daarom `405`.
- De fout die je in de browser ziet komt van het gewone `GET`-verzoek,
  dat geen CORS-header krijgt. MapLibre stuurt voor tiles meestal geen
  preflight, dus de 405 zelf veroorzaakt jouw fout niet. Een client die
  wel extra request-headers meestuurt, krijgt hem wel te zien.
- In de nieuwe build beantwoordt rampardos beide: `GET` krijgt
  `Access-Control-Allow-Origin`, en `OPTIONS` geeft `204 No Content` met
  `Access-Control-Allow-Methods: GET, HEAD, OPTIONS`. De 405 verdwijnt dus
  vanzelf met dezelfde update.

### Wat het níet is

- **Apache**: de vhost heeft geen `Header`-regels; `ProxyPass` geeft de
  headers van de backend ongewijzigd door.
- **Cloudflare**: haalt zelf geen CORS-headers weg. Een tile via de
  publieke URL gaf `cf-cache-status: DYNAMIC`, dus de respons kwam
  ongewijzigd van de origin.
- **De code in deze repo**: de middleware is correct. De standaardwaarde
  `CORS_ALLOWED_ORIGINS=*` zet `Access-Control-Allow-Origin: *`.

## Wat er moet gebeuren

Op de server moet een image draaien dat uit deze fork is gebouwd.

### Stap 1: kies hoe je aan dat image komt

**Route A: het image van de fork (aanbevolen).** De workflow
`.github/workflows/docker-build.yml` gebruikt `github.repository` als
imagenaam. In de fork publiceert elke push naar `develop` dus naar
`ghcr.io/pjorritsma/rampardos`, met de tags `develop` en `<commit-sha>`.
Controleer op
`https://github.com/pjorritsma/rampardos/pkgs/container/rampardos` of
dat zo is (GitHub Actions moet in de fork aan staan). Let op:

- Een push naar een andere branch draait alleen de tests en bouwt geen
  image. Wil je een image van zo'n branch, start de workflow dan met de
  hand: Actions → Build and Push Docker Image → Run workflow en kies de
  branch, of `gh workflow run docker-build.yml --ref <branch>`. Het
  image krijgt de tags `<branch>` en `<commit-sha>`.
- Een tag voor een branch met een `/` krijgt een `-`: de branch
  `fix/security-hardening` wordt `fix-security-hardening`.
- `latest` krijgt alleen een push naar `master`. Gebruik dus de
  branchnaam of een commit-sha, niet `latest`.
- Een nieuw package op ghcr.io is standaard privé. Maak het publiek in de
  package-instellingen, of log op de server in met
  `docker login ghcr.io` en een token met `read:packages`.

**Route B: zelf bouwen op de server.**

```bash
git clone https://github.com/pjorritsma/rampardos.git
cd rampardos
git checkout develop        # of fix/security-hardening
docker build -t rampardos:local .
```

De Dockerfile kopieert `.git/` mee (voor de commit-hash), dus bouw uit een
echte clone en niet uit een zip. De eerste build is traag, omdat
maplibre-native-c en fontnik gebouwd worden.

### Stap 2: pas `docker-compose.yml` op de server aan

Vervang de `image:`-regel:

```yaml
    image: ghcr.io/pjorritsma/rampardos:develop   # route A
    # image: rampardos:local                       # route B
```

Voeg onder `environment:` de CORS-variabele toe. Zonder deze regel bereikt
een waarde in `.env` de container niet:

```yaml
      CORS_ALLOWED_ORIGINS: ${CORS_ALLOWED_ORIGINS:-*}
```

### Stap 3: stel de nieuwe verplichte variabelen in

Deze fork gedraagt zich op een paar punten anders dan het oude image. Zie
ook README, tabel "Configuration".

| Variabele | Wat je moet weten |
|---|---|
| `METRICS_TOKEN` | Leeg = `/metrics` is dicht (404). Draai je Prometheus, zet dan een token en stuur dat mee als bearer token. |
| `ASSET_ALLOWED_HOSTS` | Marker-URLs naar privé-adressen worden geweigerd. Haal je markers op van een host in je eigen netwerk, zet die hostnaam dan hier. |
| `RENDER_RATE_PER_MINUTE` / `RENDER_RATE_BURST` | Per-IP limiet op `/staticmap` en `/multistaticmap` (standaard 60 per minuut, burst 20). Staat Poracle op één IP, controleer dan of die limiet past. `0` zet hem uit. |
| `CORS_ALLOWED_ORIGINS` | Standaard `*`. Beperken kan met een lijst, zie hieronder. |

Zet ze in `.env`, naast `docker-compose.yml`. Voeg voor
`METRICS_TOKEN` en `ASSET_ALLOWED_HOSTS` de regel ook toe aan
`environment:` als die er nog niet staat (de compose-file in de repo heeft
ze al).

#### Waarden voor `CORS_ALLOWED_ORIGINS`

```
CORS_ALLOWED_ORIGINS=*                                                  # alles toestaan (standaard, tiles zijn publiek)
CORS_ALLOWED_ORIGINS=https://beta.pogoscanner.nl                        # één site
CORS_ALLOWED_ORIGINS=https://beta.pogoscanner.nl,https://pogoscanner.nl # meerdere, met komma's
CORS_ALLOWED_ORIGINS=off                                                # CORS uit
```

Regels: schema en host precies zoals de browser ze stuurt, zonder `/` aan
het eind en zonder pad. Subdomeinen tellen apart. Staat er een niet-standaard
poort in de URL, dan hoort die erbij.

### Stap 4: herstart

```bash
docker compose pull          # alleen bij route A
docker compose up -d --force-recreate rampardos
```

Een gewone `restart` leest `.env` en de gewijzigde compose-file niet
opnieuw in.

## Controleren

Eerst direct op de backend (poort 9050, dus zonder Apache en Cloudflare):

```bash
# GET: moet access-control-allow-origin geven
curl -si -H "Origin: https://beta.pogoscanner.nl" \
  http://127.0.0.1:9050/tile/osm-bright/12/2102/1335/2/png -o /dev/null \
  | grep -i -E "^HTTP|access-control"

# Preflight: moet 204 zijn (was 405)
curl -si -X OPTIONS -H "Origin: https://beta.pogoscanner.nl" \
  -H "Access-Control-Request-Method: GET" \
  http://127.0.0.1:9050/tile/osm-bright/12/2102/1335/2/png | head -8
```

Verwacht: `HTTP/1.1 200` met `access-control-allow-origin: *` (of de
origin zelf, bij een lijst), en `HTTP/1.1 204 No Content` met
`Access-Control-Allow-Methods: GET, HEAD, OPTIONS`.

Bij een lijst in plaats van `*` kun je ook een niet-toegestane origin
proberen. Daar mag geen `access-control-allow-origin` uitkomen.

Daarna via de publieke URL, om Apache en Cloudflare mee te nemen:

```bash
curl -si -H "Origin: https://beta.pogoscanner.nl" \
  https://eventmap.pogoscanner.nl/tile/osm-bright/12/2102/1335/2/png -o /dev/null \
  | grep -i -E "^HTTP|access-control|cf-cache-status"
```

Zie je op 9050 de header wel en publiek niet, dan zit er iets tussen (zie
"Als het daarna nog niet werkt"). Test ten slotte in de browser met een
harde refresh (Ctrl+Shift+R).

## Als het daarna nog niet werkt

- **Antwoord is `application/json` van 35 bytes met een 404**: dat is niet
  rampardos (rampardos antwoordt met `text/plain`). Je praat tegen een
  andere service op die poort. Controleer met
  `sudo ss -ltnp | grep :9050` en `docker ps` welke container waar
  luistert, en met `grep -rn eventmap /etc/apache2/sites-enabled/` naar
  welke poort die vhost proxyt.
- **Cloudflare cachet tiles**: rampardos stuurt
  `Cache-Control: public, max-age=31536000`. Cachet een Cache Rule of
  Page Rule dit pad, dan kan een oud antwoord zonder CORS-header lang
  blijven staan. Purge dan de cache voor `/tile/*`.
- **Cloudflare Transform Rule, Worker of Snippet** die CORS-headers zet
  of verwijdert, naast die van rampardos. Een dubbele header
  (`*, *`) wordt door browsers geweigerd. Laat CORS op één plek
  staan, het liefst in rampardos.
- **Lijst met origins**: een typfout of een slash aan het eind levert
  geen foutmelding op, de origin wordt gewoon niet herkend. Test met de
  curl hierboven.
- **Apache-noodgreep** (alleen tot de nieuwe build draait; vereist
  `a2enmod headers`): `Header always set Access-Control-Allow-Origin "*"`
  in de vhost. Gebruik `set`, niet `add`, anders krijg je een dubbele
  header zodra de nieuwe build draait. Verwijder de regel daarna weer.

## Terugdraaien

Zet de `image:`-regel terug op `ghcr.io/lenisko/rampardos:latest` en draai
`docker compose up -d --force-recreate rampardos`. De CORS-fout komt dan
terug; de rest van de data (`Cache/`, `TileServer/`, `Markers/`) blijft
staan omdat die in volumes staan.

## Onderhoud

Omdat CORS niet in de versie van lenisko zit, draai je met dit image een
eigen afwijking. Een nieuwe release daar komt niet vanzelf binnen: je
moet hem in de fork mergen (zoals eerder is gedaan) en een nieuw image
laten bouwen.

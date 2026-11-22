# Printpit

Printpit est une imprimante virtuelle qui capture les travaux d'impression, à la manière de
[Mailpit](https://mailpit.axllent.org/) pour les e-mails. Votre application imprime vers Printpit
comme vers une vraie imprimante ; vous inspectez ensuite les travaux reçus (langage détecté,
taille, contenu brut) dans une interface web ou via une API REST, sans papier ni matériel.

Fonctionnalités de cette version :

- imprimantes virtuelles sur le port RAW (JetDirect, TCP 9100 et suivants) ;
- détection du langage reçu : PDF, PostScript, PCL, PWG Raster, URF, ZPL, EPL, ESC/POS, texte (sinon binaire) ;
- interface web temps réel et API REST (attente d'un travail, simulation de pannes) ;
- imprimantes déclarées dans l'interface, dans un fichier YAML ou par l'API ;
- image Docker minimale (binaire statique, base `scratch`, moins de 25 Mio).

## Démarrage rapide

```sh
git clone https://github.com/printpit/printpit.git && cd printpit
docker compose up -d --build
```

L'interface est disponible sur <http://localhost:8631>. Le `compose.yaml` fourni déclare deux
imprimantes (voir `printpit.example.yaml`) : une Zebra 4×6 sur le port 9100 et un ticket 80 mm sur
le port 9101.

Envoyer une étiquette de test :

```sh
printf '^XA^FO50,50^ADN,36,20^FDBonjour^FS^XZ' | nc -q1 <hôte> 9100
```

Le travail apparaît aussitôt dans l'interface, et sur `http://<hôte>:8631/api/v1/jobs`.

## Déclarer des imprimantes

### Dans l'interface

Bouton d'ajout d'imprimante : choisir un modèle prédéfini (Bureautique A4, Zebra ZD421 203 dpi,
Zebra 300 dpi 100×150, Epson TM-T88 80 mm, Ticket 57 mm) puis ajuster les champs.

### Par fichier YAML

Pointer `PRINTPIT_CONFIG` vers un fichier (voir `printpit.example.yaml`). Chaque entrée peut partir
d'un modèle (`preset`) et surcharger n'importe quel champ ; `slug` est obligatoire. Les imprimantes
issues du fichier sont rechargées à chaque démarrage.

```yaml
printers:
  - slug: zebra-4x6
    preset: zebra-zd421-203
    raw: {enabled: true, port: 9100}
  - slug: ticket-80
    preset: epson-tm-t88
    raw: {enabled: true, port: 9101}
```

### Par l'API

Les requêtes `POST` et `PUT` doivent porter `Content-Type: application/json` (sinon réponse 415,
`{"error":"unsupported_media_type"}`).

```sh
# Liste des modèles prédéfinis
curl -s http://localhost:8631/api/v1/presets

# Créer une imprimante à partir d'un modèle, en surchargeant le port
curl -s -X POST http://localhost:8631/api/v1/printers \
  -H 'Content-Type: application/json' \
  -d '{"preset":"receipt-57","slug":"caisse","raw":{"enabled":true,"port":9102}}'

# Lister / supprimer
curl -s http://localhost:8631/api/v1/printers
curl -s -X DELETE http://localhost:8631/api/v1/printers/caisse
```

## Simuler une panne

Types : `offline`, `slow`, `media-empty`, `door-open`, `paused`, `reject`, `http-500`.
`once` limite la panne à un seul travail ; il est refusé (réponse 400) pour `media-empty`,
`door-open` et `paused`, dont l'effet dure tant que la panne est active.

Comportement de chaque panne sur le port RAW :

| Panne | Effet en RAW |
| --- | --- |
| `offline` | Connexion refusée (listener fermé) ; avec `once`, la prochaine connexion est coupée par un RST puis la panne disparaît |
| `slow` | Retard (`delayMs`) à l'acceptation de la connexion ; avec `once`, seulement pour le prochain vrai travail (une connexion d'état seule ne la consomme pas) |
| `media-empty`, `door-open`, `paused` | Le travail est reçu mais retenu (statut `held`) ; il est libéré à la levée de la panne ou à son remplacement par une panne qui ne retient pas. L'état est reflété dans les réponses `~HS` / `~HQES` (ZPL) et `DLE EOT` / ASB (ESC/POS) |
| `reject` | Le travail est enregistré avec le statut `rejected` et la raison de la panne |
| `http-500` | Sans objet en RAW (effet en IPP, prévu au plan 2) : ignorée, ni effet ni consommation |

Les requêtes d'état en tête de connexion (`~HS`, `DLE EOT`, `GS a`) reçoivent une réponse mais ne
sont pas conservées dans les données brutes du travail.

**Limite** : un travail correspond à une connexion. Un client qui garde le socket ouvert et sonde
plus souvent que `PRINTPIT_RAW_IDLE_TIMEOUT` voit son étiquette enregistrée seulement à la
fermeture de la connexion.

```sh
# Imprimante hors ligne
curl -s -X PUT http://localhost:8631/api/v1/printers/zebra-4x6/fault \
  -H 'Content-Type: application/json' \
  -d '{"type":"offline","once":false}'

# Réponse lente (2 s)
curl -s -X PUT http://localhost:8631/api/v1/printers/zebra-4x6/fault \
  -H 'Content-Type: application/json' \
  -d '{"type":"slow","delayMs":2000,"once":false}'

# Retour à la normale
curl -s -X DELETE http://localhost:8631/api/v1/printers/zebra-4x6/fault
```

## Consulter les travaux (et les attendre dans un test)

```sh
curl -s http://localhost:8631/api/v1/jobs                    # liste
curl -s http://localhost:8631/api/v1/jobs/<id>               # détail
curl -s http://localhost:8631/api/v1/jobs/<id>/raw -o job.bin # données brutes
curl -s -X DELETE http://localhost:8631/api/v1/jobs          # tout effacer
```

`jobs/wait` bloque jusqu'à l'arrivée d'un nouveau travail (code 408 en cas de délai dépassé),
pratique dans des tests automatisés. Filtres : `printer`, `language`, `status` ; `timeout`
(ex. `30s`) et `since` (horodatage RFC 3339).

Par défaut `since` vaut « maintenant » : un travail arrivé avant l'appel n'est pas vu. Pour ne rien
manquer, notez l'instant t0 **avant** d'envoyer l'impression, puis passez `since=t0` :

```sh
t0=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
printf '^XA^FDtest^FS^XZ' | nc -q1 <hôte> 9100
curl -s "http://localhost:8631/api/v1/jobs/wait?printer=zebra-4x6&language=zpl&timeout=30s&since=$t0"
```

Le flux temps réel (SSE) est sur `/api/v1/events`, l'état de santé sur `/api/v1/health`.

## Configuration

Tout se règle par variables d'environnement.

| Variable | Défaut | Rôle |
| --- | --- | --- |
| `PRINTPIT_DATA` | `/data` | Dossier de stockage (imprimantes créées dans l'IHM, travaux) |
| `PRINTPIT_UI_ADDR` | `:8631` | Adresse d'écoute de l'IHM et de l'API |
| `PRINTPIT_CONFIG` | _(vide)_ | Chemin du fichier YAML d'imprimantes |
| `PRINTPIT_UI_AUTH` | _(vide)_ | `utilisateur:motdepasse` : active l'authentification Basic (sauf `/api/v1/health`) |
| `PRINTPIT_RAW_IDLE_TIMEOUT` | `3s` | Inactivité après laquelle un travail RAW est considéré comme terminé |
| `PRINTPIT_MAX_JOBS` | `1000` | Nombre maximal de travaux conservés (`0` : sans limite) |
| `PRINTPIT_MAX_AGE` | `0` | Durée maximale de conservation, ex. `72h` (`0` : désactivé) |
| `PRINTPIT_MAX_JOB_SIZE` | `268435456` | Taille maximale d'un travail, en octets (256 Mio) |

## Ports

| Port | Usage |
| --- | --- |
| 8631 | IHM web et API REST |
| 9100 et suivants | Un port RAW (JetDirect) par imprimante, entre 1024 et 65535 |

### Ports inférieurs à 1024

L'image s'exécute en utilisateur non-root (65532). Le binaire porte la capacité
`cap_net_bind_service`, ce qui lui permet d'écouter sur un port privilégié, par exemple
`PRINTPIT_UI_ADDR=:631`. Si votre moteur d'images perd cet attribut étendu et que l'écoute échoue,
exécutez le conteneur en root (`user: "0:0"` dans le compose). Les ports RAW des imprimantes
restent limités à 1024-65535.

## Sécurité

En `network_mode: host` sans `PRINTPIT_UI_AUTH`, tout poste du réseau local peut créer des
imprimantes via l'API, ce qui ouvre des ports (≥ 1024) sur l'hôte. Définissez `PRINTPIT_UI_AUTH`
sur un réseau partagé ; l'authentification Basic circule en clair sur HTTP, ne l'exposez donc pas
hors d'un réseau de confiance.

## Joindre Printpit depuis une autre stack Docker

Avec `network_mode: host`, Printpit écoute sur l'hôte : depuis un autre conteneur, utilisez
l'**adresse IP de l'hôte** (ou `host.docker.internal` avec `extra_hosts: ["host.docker.internal:host-gateway"]`),
et non `localhost`, qui désignerait le conteneur appelant.

```sh
printf '^XA^FDtest^FS^XZ' | nc <ip-de-l-hôte> 9100
```

Variante bridge : retirez `network_mode: host`, publiez les ports (`"8631:8631"`, `"9100:9100"`, et à la main ceux des imprimantes créées dans
l'interface) et
joignez Printpit par le nom du service sur le réseau commun des stacks ; la découverte automatique
(mDNS, prévue) n'y fonctionne pas.

## Variantes de l'image

| Tag | Contenu |
| --- | --- |
| `latest` | Image minimale : capture et inspection des travaux (< 25 Mio) |
| `full` | À venir : rendu des travaux en images |

Construire une version étiquetée : `docker build --target latest --build-arg VERSION=1.0.0 -t printpit:1.0.0 .`

## Licence

[MIT](LICENSE).

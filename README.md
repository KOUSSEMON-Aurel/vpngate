# vpngate

Client pour [vpngate.net](https://www.vpngate.net/).

![vpngate](vpngate.gif)

Ce client récupère la liste des serveurs de relais fournis par vpngate.net, permet de les filtrer et de se connecter au serveur de son choix.

Particularité de ce fork : **chaque serveur est vérifié par un vrai probe OpenVPN avant d'être proposé**, car beaucoup de serveurs vpngate.net sont pleins ou en maintenance : ils répondent sur TCP/TLS mais rejettent l'authentification. Un simple test de ping TCP ne suffit donc pas à les détecter.

Vérifiez votre IP et votre région sur <https://ipinfo.io/json>, ou :

```shell
curl ipinfo.io
```

## Prérequis

- [OpenVPN](https://openvpn.net/)
- macOS, Linux, ou Windows

## Installation

### Script d'installation (Linux et macOS)

```shell
curl -fsSL https://raw.githubusercontent.com/KOUSSEMON-Aurel/vpngate/main/install.sh | bash
```

Le script installe le binaire (release GitHub, sinon `go install`), puis les
dépendances détectées par le gestionnaire de paquets (apt, dnf, pacman, brew) :
`openvpn`, `wireguard-tools`, et `wgcf` quand Go est disponible. Il ne fait
jamais échouer l'installation si une dépendance optionnelle manque.

### Homebrew (macOS et Linux)

```shell
brew install openvpn davegallant/public/vpngate
```

### Windows

Installez OpenVPN depuis le [site officiel](https://openvpn.net/community-downloads/), téléchargez l'archive de la release Windows et extrayez-la. Ouvrez ensuite une invite de commandes *en tant qu'administrateur* et lancez `vpngate.exe` (ou, si vous avez installé le binaire dans le `PATH`, `vpngate`).

> Sur Windows, `vpngate connect` fonctionne sans `sudo` : il crée l'interface TUN via le driver OpenVPN (WinTun) installé au préalable.

### Interface graphique (Tauri 2 — desktop Linux/macOS/Windows)

Le GUI est une app **Tauri 2** (React + Vite dans `gui/`) qui communique avec le binaire Go via une **API HTTP locale**. Le binaire Go (`vpngate serve`) tourne en arrière-plan comme sidecar Tauri et expose une API REST sur `http://127.0.0.1:1865` (CORS `*`). Le frontend React parle `fetch` pur (pas d'invoke Tauri pour l'API) : la même interface tourne sur desktop (localhost) et mobile (base URL configurable dans `localStorage["vpngate.apiBase"]`).

**Architecture** :
- `vpngate serve` — backend HTTP (Go) : `GET /api/health`, `GET /api/servers?country&proto&transport&source&min_score&max_ping&refresh=1`, `GET /api/status`, `POST /api/connect`, `POST /api/disconnect`, `GET /api/logs`. Le sidecar est lancé automatiquement par Tauri ; la fermeture de l'app coupe son stdin → arrêt propre du tunnel.
- `gui/` — frontend React : onglets **Serveurs** (filtres source/transport/pays/score, connexion par ligne + "Aléatoire") et **Logs** (rafraîchissement auto 3 s). UI française, sombre.
- `gui/src-tauri/` — shell Rust Tauri 2 (`tauri-plugin-shell`) qui spawne le sidecar.

**Prérequis** :
- [Node.js](https://nodejs.org/) (npm)
- [Rust](https://rustup.rs/) (target `x86_64-pc-windows-msvc` sous Windows / `x86_64-unknown-linux-gnu` sous Linux/macOS)
- [Go](https://go.dev/doc/install) (CGO désactivé pour le sidecar statique)
- Sous **Windows** : *Visual Studio Build Tools* avec "Desktop development with C++" (requis par Tauri + le linker MSVC).

**Étapes (tous OS)** :

```shell
# 1. Entrer dans le répertoire GUI
cd gui

# 2. Build du binaire Go sidecar (statique, cross-compile possible)
#    Sur Linux/macOS (cible hôte) :
./scripts/build-sidecar.sh
#    Sur Windows (cross-compile depuis Linux/WSL) :
CGO_ENABLED=0 GOOS=windows go build -o gui/src-tauri/binaries/vpngate-x86_64-pc-windows-msvc.exe .
#    Le binaire doit se nommer vpngate-<triple> (.exe sous Windows) dans gui/src-tauri/binaries/
#    pour que Tauri le retrouve automatiquement.

# 3. Installer les dépendances Node et builder le frontend
npm install
npm run build        # tsc && vite build

# 4a. Mode développement (frontend + app Tauri locale, hot-reload)
npm run tauri dev
#    → lance le frontend sur http://localhost:5173 et spawne `vpngate serve` côté Tauri.

# 4b. Build release (bureau + installer, pas de bundling d'OS)
npm run tauri build
#    → produit le bureau (deb/appimage/dmg/msi) dans gui/src-tauri/target/release/bundle/
#       et copie le sidecar dans le bundle.
```

**Fonctionnement** :
- `tauri dev` / `tauri build` spawn `vpngate serve` comme sidecar (via `tauri-plugin-shell`). Le sidecar écoute sur `127.0.0.1:1865`.
- Le frontend appelle `http://127.0.0.1:1865/api/*` en `fetch` (CORS `*` autorisé).
- Sur mobile, la même frontend parle le même API contre un daemon distant (`--addr 0.0.0.0:1865`), la base URL étant dans `localStorage["vpngate.apiBase"]`.
- À la fermeture de l'app, le pipe stdin du sidecar se ferme → `vpngate serve` arrête le tunnel proprement (pas d'orphelin).

**Dépannage** :
- **Windows « no suitable environment found »** : installer les *Visual Studio Build Tools* avec "Desktop development with C++" (MSVC). Tauri 2 exige MSVC sous Windows.
- **`vpngate` introuvable côté Tauri** : vérifier que le binaire est dans `gui/src-tauri/binaries/vpngate-<triple>` (ou `.exe` sous Windows) avec le bon triple (`rustc -vV | sed -n 's/^host: //p'`).
- **Frontend ne touche pas l'API** : vérifier que `vpngate serve` tourne (`curl http://127.0.0.1:1865/api/health`) et que le `devUrl`/`baseURL` est cohérent.
- **Pas de TUN / openvpn** : le GUI appelle `vpngate connect` ; il faut `openvpn` dans le `PATH` et les droits (sudo / WinTun driver).

### Compilation depuis les sources

Prérequis : [Go](https://go.dev/doc/install).

```shell
git clone https://github.com/KOUSSEMON-Aurel/vpngate.git
cd vpngate
go build -o vpngate .
```

Cross-compilation (à partir de n'importe quel OS) :

```shell
CGO_ENABLED=0 go build -o vpngate-windows.exe .      # Windows
CGO_ENABLED=0 go build -o vpngate-darwin .           # macOS
CGO_ENABLED=0 go build -o vpngate-linux .            # Linux
```

Ou installez directement le binaire dans `$GOBIN` :

```shell
CGO_ENABLED=0 go install github.com/KOUSSEMON-Aurel/vpngate@latest
```

Assurez-vous que le chemin des binaires Go est accessible :

```shell
echo 'export PATH=$PATH:$HOME/go/bin' >> ~/.profile
source ~/.profile
```

## Utilisation

La référence complète des commandes est dans [la doc CLI](docs/cli/vpngate.md).

> Sur macOS (Homebrew), ajoutez openvpn au PATH : `export PATH=$(brew --prefix openvpn)/sbin:$PATH`

> Sur Windows, `vpngate connect` fonctionne sans `sudo` (l'interface TUN est créée via le driver OpenVPN WinTun) ; sur Linux/macOS, `sudo` est nécessaire pour ouvrir le périphérique TUN.

### Se connecter

```shell
# choix interactif dans le TUI, avec santé vérifiée en direct
sudo vpngate connect --country Japan

# connexion au serveur vérifié le plus rapide, sans prompt
sudo vpngate connect --best --country Japan

# serveur aléatoire avec filtres de qualité
sudo vpngate connect --random --country Japan --max-ping 100 --min-score 500000

# transport vpnbook explicite (tcp443 par défaut ; tcp80, udp53, udp25000 disponibles)
sudo vpngate connect us16 --transport udp53

# protocole non-OpenVPN sur les relais vpngate (strongSwan/xl2tpd ou sstp-client requis)
sudo vpngate connect public-vpn-55 --protocol l2tp/ipsec
sudo vpngate connect public-vpn-55 --protocol sstp
```

> `openvpn` crée une interface réseau : lancez `connect` avec `sudo` ou un utilisateur ayant les droits élevés.
>
> **Alternative sans sudo (Linux)** : donnez à openvpn la seule capability nécessaire, une fois pour toutes, puis lancez `connect` normalement (le TUI fonctionne aussi sans sudo) :
>
> ```shell
> sudo setcap cap_net_admin+ep /usr/bin/openvpn
> vpngate connect --country Japan
> ```
>
> Si votre système utilise systemd-resolved, la restauration du DNS par openvpn déclenche un prompt polkit à chaque connexion/déconnexion. Autorisez-la une fois pour toutes, puis **redémarrez polkit** (les règles ne sont lues qu'au démarrage) :
>
> ```shell
> sudo mkdir -p /etc/polkit-1/rules.d
> sudo tee /etc/polkit-1/rules.d/50-resolvconf.rules <<'EOF'
> polkit.addRule(function(action, subject) {
>     if (action.id == "org.freedesktop.resolve1.revert" ||
>         action.id == "org.freedesktop.resolve1.set-dns-servers" ||
>         action.id == "org.freedesktop.resolve1.set-domains" ||
>         action.id == "org.freedesktop.resolve1.set-dnssec" ||
>         action.id == "org.freedesktop.resolve1.set-dns-over-tls" ||
>         action.id == "org.freedesktop.resolve1.set-link-llmnr" ||
>         action.id == "org.freedesktop.resolve1.set-link-mdns") {
>         return polkit.Result.YES;
>     }
> });
> EOF
> sudo systemctl restart polkit
> ```

### Se connecter à Cloudflare WARP

```shell
sudo vpngate warp
```

WARP utilise **wgcf** (enregistrement de compte + profil WireGuard, amené
avec `wg-quick`) quand il est installé, sinon **warp-cli** en repli.

- Avec le backend wgcf : `wgcf` et `wg-quick` doivent être installés ; le
  profil est créé automatiquement dans `~/.config/wgcf/wgcf-profile.conf`
  (chemin surchargeable avec `--wgcf-config`). Nécessite `sudo` (interface tun).
- Avec le backend warp-cli : `warp-cli` doit être connecté au préalable
  (`warp-cli register --accept-tos && warp-cli connect`).

### Lister

```shell
# navigateur live (TUI) avec statut/latence/score de chaque serveur
vpngate list --tui --health-check

# serveurs japonais triés par ping le plus bas
vpngate list --country Japan --sort ping

# serveurs US à fort score en JSON
vpngate list --country us --min-score 1000000 --output json

# uniquement les serveurs d'une source donnée (vpngate, vpnbook, warp)
vpngate list --source warp

# table simple, un seul passage de vérification, pas de TUI
vpngate list --tui=false --watch=false --health-check
```

### En arrière-plan

Démarrez la connexion en tâche de fond puis consultez-la, suivez son journal ou déconnectez-vous plus tard. `status`, `logs` et `disconnect` nécessitent aussi `sudo`, car l'état du daemon n'est lisible que par l'utilisateur qui a lancé `connect -d` (root) :

```shell
sudo vpngate connect -d --country Japan
sudo vpngate status
sudo vpngate logs -f
sudo vpngate disconnect
```

### Cache

```shell
vpngate cache path      # emplacement du cache
vpngate cache clear     # vide le cache
vpngate list --refresh  # rafraîchit la liste avant de lister
vpngate list --no-cache # ignore le cache
```

## Vérification réelle des serveurs

vpngate.net référence des centaines de serveurs, mais beaucoup sont pleins ou en maintenance : ils acceptent la connexion TCP/TLS puis rejettent l'authentification (`AUTH_FAILED`). Un contrôle de type « ping TCP » ne peut pas les distinguer d'un serveur sain.

Avant de connecter (ou de lister avec `--health-check`), vpngate lance donc un **vrai probe OpenVPN** sur chaque candidat en exécutant le binaire `openvpn`, et ne marque utilisable que le serveur qui complète la négociation (`PUSH_REPLY`). Les serveurs qui répondent `AUTH_FAILED` sont affichés comme inutilisables, et l'échec TCP/TLS est distingué (`unreachable`/`timeout`).

La vérification est **continue** : les résultats sont revérifiés en arrière-plan (toutes les `--watch-interval`, 30s par défaut) pendant que la liste reste affichée.

Comportement configurable :

| Option | Défaut | Description |
|---|---|---|
| `--health-check` | connect: true / list: false | probe OpenVPN réel avant sélection/listage |
| `--health-concurrency` | `10` | nombre de probes en parallèle |
| `--health-timeout` | `5s` | délai max par serveur |
| `--tui` | `true` | TUI interactif quand on est sur un terminal |
| `--watch` | `true` | revérification continue en arrière-plan |
| `--watch-interval` | `30s` | fréquence de revérification |

### Sonde OpenCode (modèles gratuits)

Le TUI indique, pour chaque relais, si les modèles gratuits OpenCode sont utilisables : `o` teste le relais sélectionné, `O` teste tous les relais déjà vérifiés. OpenCode Zen réserve l'essai gratuit au client officiel (prompt de titre exact, identifiants de session et empreinte TLS/Bun) : une requête `curl` ou Go reçoit toujours `429`. La sonde exécute donc le client Bun dans Docker.

Construire l'image une fois (environ 400 Mo) :

```shell
just docker-opencode-probe
# ou
docker build -t vpngate-oc-probe docker/opencode-probe
```

L'image épingle Bun 1.4.4, la version utilisée par OpenCode 1.19.5. Si OpenCode est mis à jour, reconstruire l'image avec la version correspondante.

Badges : `● OK` (quota disponible), `~ 429` (IP déjà limitée), `! CF` (Cloudflare). En cas d'échec, le badge indique la cause : `? tun` (tunnel), `? t/o` (timeout), `? img` (image absente), `? dkr` (Docker), `? net` (pas de route), `? 5xx`/`? 4xx` (HTTP), `? err` (autre). Le détail complet s'affiche dans le panneau et le pied de page.

## Garde-fou du tunnel connecté

Une fois connecté, vpngate surveille le tunnel vivant et le **répare ou le laisse tranquille** intelligemment. Les relais vpngate.net sont communautaires et leur sortie (egress) est souvent partielle ou instable — un seul endpoint de santé provoquait des faux négatifs (tunnel tué à tort → chaîne de reconnexion → « all 8 attempted relays failed »).

Le check de santé est donc **multi-endpoints** : `www.gstatic.com/generate_204`, `www.google.com/generate_204`, `https://1.1.1.1/cdn-cgi/trace` et `https://8.8.8.8/` sont sondés en parallèle, et **une seule réponse HTTP quelconque** (n'importe quel code) suffit à considérer le tunnel vivant. Deux endpoints sont en IP pure (pas de dépendance au DNS du tunnel).

Le watchdog n'est pas brutal :

- **Fenêtre de grâce** : aucun check pendant les 30 premières secondes après connexion.
- **Seuil de 5 échecs consécutifs** (toutes les 10 s) avant de couper et de passer au relais suivant : un à-coup d'egress ne fait plus tomber une connexion saine.
- Seul un relais dont **tous** les endpoints échouent en continu (~80 s) est déclaré mort et remplacé.

### Mettre le garde-fou en pause

Pendant la connexion, appuyez sur **`p`** dans le TUI : le footer passe de `[p] health on` à `[p] health off` et le watchdog cesse de sonder — **une connexion vivante n'est alors jamais coupée par vpngate**, même sur un relais à l'egress chaotique. Re-appuyez sur `p` pour reprendre la surveillance.

En ligne de commande, le garde-fou se désactive complètement avec `--tunnel-health-check=false` :

```shell
sudo vpngate connect --tunnel-health-check=false
```

Comportement configurable (sondes toutes les 10 s, grâce de 30 s, seuil de 5 échecs — valeurs internes) :

| Option | Défaut | Description |
|---|---|---|
| `--tunnel-health-check` | `true` | surveille le tunnel une fois connecté (sondes HTTPS multi-endpoints) |

## Publication et déploiement (Release & Push)

Des commandes automatisées sont disponibles pour versionner, synchroniser (Android, Tauri, Web) et pousser automatiquement sur GitHub :

### Via Git (`git p`)

```shell
# Mode interactif (affiche le menu avec choix de version)
git p

# Mode automatique avec patch :
git p patch

# Mode automatique avec version mineure :
git p minor

# Mode push standard :
git p normal
```

### Via Just (`just push`)

```shell
# Incrémente le patch, met à jour Android (versionCode + versionName), Tauri, Web, commit, tag et push :
just push patch

# Pour une mise à jour mineure :
just push minor

# Pour un simple push sans changer de version :
just push normal
```

## Notes

- Je ne maintiens aucun des serveurs de vpngate.net (connexion à ces serveurs à vos risques et périls).
- Beaucoup de serveurs listés déclarent une politique de logs de 2 semaines.

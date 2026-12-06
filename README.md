# taki

*taki* (Quechua): song. ![](docs/taki.jpg)

Downloads Deezer albums as FLAC and moves them into a tidy library. A web UI and an HTTP API wrap the [godeez](https://github.com/mathismqn/godeez) CLI, which is built into taki: every download is verified with `flac --test`, tagged, given a cover, and moved to `<genre>/<artist>/<year> - <album>`. The library pages list albums with problems (missing tags, covers, odd names) and fix them, one at a time or all of a kind. Every change goes to an audit log and can be undone from there.

```sh
make run   # builds, copies config.example.yaml to config.yaml on the first run
```

Then open http://localhost:8080/ui/ and set the Deezer ARL under Settings.

## Features

- **Downloads**: FLAC only. Tracks Deezer cannot serve in FLAC fail the download instead of falling back to MP3. Jobs run one at a time.
- **Tags and covers**: edit tags per album, suggest them from MusicBrainz, and choose a cover from the download, an upload or Deezer.
- **Library**: browse by artist or album, filtered by genre, with the albums added last on top. Checks every album against the naming and tagging rules and fixes what it can. ReplayGain is added to albums moved in.
- **New releases**: the library's artists are checked on Deezer for albums from the last 90 days that the library does not have.
- **Audit log**: a JSON Lines file of every download, edit and move, with old and new values. Tag edits, renames and folder moves in the library can be undone from the log page; cover changes cannot, as the old images are not kept.
- **Metrics**: Prometheus metrics on a separate listener: errors, downloads waiting to be moved, library size and issues, new releases.

Without further configuration, the UI and API have no login: listen on loopback and put a reverse proxy with authentication in front, or configure an OpenID Connect login (see [Login](#login)).

## Requirements

- `flac` and `metaflac`.
- A Deezer account and its ARL cookie.

godeez is built into taki. The container image contains flac and metaflac too.

## Configuration

A YAML file, `config.yaml` by default (`-config` to change it). Every option is described in [config.example.yaml](config.example.yaml); the important ones:

| Key | Default | Description |
|---|---|---|
| `listen` | `:8080` | Address of the UI and API. |
| `basePath` | | Path prefix to serve taki under, e.g. `/taki` behind a reverse proxy. The proxy must forward `/taki/` unchanged, without stripping the prefix. `/healthz` and `/readyz` are also served at `/`. |
| `downloadDir` | required | Where albums are downloaded, one directory per album. taki keeps its state in `.taki` inside. |
| `libraryDir` | | The permanent library. Optional, and must exist. |
| `libraryReadOnly` | `false` | Show the library and its issues, but never change albums already in it. |
| `musicbrainzContact` | | Email address or URL sent to MusicBrainz, as its API requires. MusicBrainz lookups are off without it. |
| `metricsListen` | | Address of the Prometheus metrics server. Off when empty. |
| `oidc` | | Require a login with an OpenID Connect provider, optionally with a role. See [Login](#login). |
| `godeez` | built in | Path to a godeez binary to use instead of the built-in one. It should be the same version or close to it. |
| `metaflac`, `flac` | looked up in `PATH` | Paths to the binaries. taki refuses to start if one is missing. |

The Deezer ARL is set in the UI, with `PUT /settings/arl`, or with the `DEEZER_ARL` environment variable. One saved in the UI is stored in `<downloadDir>/.taki/arl.json`, and it is never written to the audit log.

## Login

With an `oidc` block in the config, taki requires a login with an OpenID Connect provider such as Keycloak, for the UI and the API alike. There are no roles within taki: whoever logs in may do everything. To keep the other accounts of the provider out, set `requiredRole`; only accounts that have it can log in.

With Keycloak:

1. Create an OpenID Connect client, e.g. `taki`, with client authentication on and the standard flow.
2. Add `https://<host><basePath>/auth/callback` to its valid redirect URIs, and `https://<host><basePath>/auth/logged-out` to its valid post logout redirect URIs.
3. Create a realm role, e.g. `taki`, or a client role on the `taki` client, and assign it to the users or a group of the users who may use taki.
4. Configure taki:

```yaml
oidc:
  issuer: https://sso.example.com/realms/home
  clientId: taki
  clientSecretFile: /etc/taki/oidc-secret
  redirectURL: https://music.example.com/taki/auth/callback
  requiredRole: taki
```

Keycloak puts realm and client roles into the access token by default, where taki finds them; other providers can name the claim with `roleClaim`, e.g. `groups`. The role is checked when logging in, so taking it away takes effect when the session ends (`sessionTTL`, default 12h). Sessions are kept in a signed cookie; the key is in `<downloadDir>/.taki/session.key`, and deleting it logs everyone out. The audit log records who made each change.

API calls need the session cookie as well and get `401` without one; `/healthz`, `/readyz` and the metrics server need no login.

## API

The API is described in [api/openapi.yaml](api/openapi.yaml), and requests are validated against it. It covers downloads and jobs, album tags, covers and tracks, MusicBrainz lookups, moves into the library, and settings. `/healthz` and `/readyz` are served on both listeners.

## Deployment

### Container

Each release is published as a multi-arch image (`linux/amd64`, `linux/arm64`) to `ghcr.io/soerenschneider/taki`, tagged with the version (`0.1.0`, `0.1`) and `latest`. It runs as uid 1000 with `/downloads` and `/library` as volumes. [deploy/docker/compose.yaml](deploy/docker/compose.yaml) is an example:

```sh
docker compose -f deploy/docker/compose.yaml up -d
```

The image is signed keyless with cosign by the release workflow, and has an SBOM and build provenance attached:

```sh
cosign verify ghcr.io/soerenschneider/taki:latest \
  --certificate-identity "https://github.com/soerenschneider/taki/.github/workflows/release-please.yml@refs/heads/main" \
  --certificate-oidc-issuer "https://token.actions.githubusercontent.com"
```

### systemd

[deploy/systemd/taki.service](deploy/systemd/taki.service) is a hardened unit; its header lists the install steps.

## Development

```sh
make build            # ./taki
make check            # gofmt, go vet, generated code, tests
make tests            # tests with the race detector and coverage
make generate         # regenerate api/api.gen.go after changing api/openapi.yaml
make pre-commit-init  # install the pre-commit, commit-msg and pre-push hooks
```

The tests that write real FLAC files need `flac` and `metaflac`, and are skipped without them. Commit messages follow [Conventional Commits](https://www.conventionalcommits.org): release-please derives versions and the changelog from them.

## Releases

release-please opens a release PR on every push to main. Merging it tags the release, and the release workflow builds the binaries and the image, and signs both with cosign.

Builds are reproducible: the Makefile pins the Go toolchain from `go.mod` and strips paths, VCS data and build IDs, so `make release` on a tag produces the same binaries on any host. `make signed-release` uses that: it rebuilds a published release, checks that it is byte-identical, and adds a signify signature of its checksums.

### Verifying a release

```sh
# cosign: made by this repository's release workflow
cosign verify-blob checksum.sha256 \
  --bundle checksum.sha256.sigstore.json \
  --certificate-identity "https://github.com/soerenschneider/taki/.github/workflows/release-please.yml@refs/heads/main" \
  --certificate-oidc-issuer "https://token.actions.githubusercontent.com"

# signify, if the release has a checksum.sha256.sig
signify -V -p github.pub -m checksum.sha256

# then the binaries themselves
sha256sum --ignore-missing -c checksum.sha256
```

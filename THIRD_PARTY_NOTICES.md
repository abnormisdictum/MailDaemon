# Third-party notices

MailDaemon is licensed under the GNU General Public License, version 3 (see [LICENSE](LICENSE)).
It uses the open-source software listed below. Each component keeps its own license and
copyright; the license links lead to the full terms. Thank you to all of these projects
and their authors.

Covered: the Go server, and the container image published from this repository.

This list was compiled on 2026-12-10 from the dependency information of this repository and
the registries named below. It is a best-effort credit list, not legal advice. If you notice
a mistake or a missing project, please open an issue.

## Go server

| Component | Credit | License |
| --- | --- | --- |
| [Go standard library](https://go.dev) (compiled into the binary) | The Go Authors | [BSD-3-Clause](https://go.dev/LICENSE) |
| [lib/pq](https://github.com/lib/pq), PostgreSQL driver | The lib/pq authors | [MIT](https://github.com/lib/pq/blob/main/LICENSE) |

## Web interface

| Component | Credit | License |
| --- | --- | --- |
| [Material Design Icons](https://pictogrammers.com/library/mdi/) (selected icons embedded as SVG paths in `internal/web/static/icons-data.js`) | Pictogrammers and contributors | [Pictogrammers Free License](https://github.com/Templarian/MaterialDesign/blob/master/LICENSE) (Apache-2.0 for the icons, MIT for the code) |

The versions are those in `go.mod`.

## Container image

The image contains the server binary on top of the
[distroless](https://github.com/GoogleContainerTools/distroless) `static` image, which is built
from Debian packages. Per the distroless documentation it contains the CA certificates, a
`/etc/passwd` entry, a `/tmp` directory and the timezone database. The Go build stage
(Alpine Linux with the Go toolchain) is only used to compile and is not part of the image.

| Component | Credit | License |
| --- | --- | --- |
| [distroless](https://github.com/GoogleContainerTools/distroless) build files | Google LLC and contributors | [Apache-2.0](https://github.com/GoogleContainerTools/distroless/blob/main/LICENSE) |
| [ca-certificates](https://packages.debian.org/stable/ca-certificates) (Debian); certificate data from [Mozilla](https://wiki.mozilla.org/CA) | Debian contributors; Mozilla contributors | Mozilla data: MPL-2.0; Debian files: GPL-2+; [copyright file](https://metadata.ftp-master.debian.org/changelogs/main/c/ca-certificates/stable_copyright) |
| [tzdata](https://tracker.debian.org/pkg/tzdata) (Debian), from the [IANA time zone database](https://www.iana.org/time-zones) | Debian contributors; the tz database maintainers | [copyright file](https://metadata.ftp-master.debian.org/changelogs/main/t/tzdata/stable_copyright) |

Each Debian package in the image carries its own copyright file under `/usr/share/doc/<package>/`.
Debian source packages are available from [sources.debian.org](https://sources.debian.org).
License texts: [MPL-2.0](https://www.mozilla.org/MPL/2.0/),
[GPL-2.0](https://www.gnu.org/licenses/old-licenses/gpl-2.0.html),
[Apache-2.0](https://www.apache.org/licenses/LICENSE-2.0).

## Used but not distributed

`docker-compose.yaml` starts [PostgreSQL](https://www.postgresql.org) with the
[pgvector](https://github.com/pgvector/pgvector) extension from the `pgvector/pgvector` image.
It is pulled from its own registry by whoever runs the compose file and is not part of this project's
releases. PostgreSQL is under the [PostgreSQL License](https://www.postgresql.org/about/licence/) and
pgvector under the [PostgreSQL License](https://github.com/pgvector/pgvector/blob/master/LICENSE).

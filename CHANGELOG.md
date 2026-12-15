# Changelog

## [1.2.0](https://github.com/soerenschneider/taki/compare/v1.1.0...v1.2.0) (2026-12-15)


### Features

* **auth:** add optional OIDC login ([2049204](https://github.com/soerenschneider/taki/commit/2049204bfdbf18a5735496932e5d80200d0f15c5))
* **discography:** mark unreleased albums as upcoming ([196f502](https://github.com/soerenschneider/taki/commit/196f50250a227e3b447ab4b27dbc4e4cbeadc7fd))
* **downloads:** separate upcoming jobs, hide old ones, dismiss failures ([0c3d97d](https://github.com/soerenschneider/taki/commit/0c3d97da0f4fdedfc2a0661c8df42b31d531bf8c))
* **library:** support disc folders inside albums ([58bb881](https://github.com/soerenschneider/taki/commit/58bb8812aab107b47be81d921c68baf3e5e45a2a))
* **musicbrainz:** cache responses and honour Retry-After ([0d14212](https://github.com/soerenschneider/taki/commit/0d142125bd35d9677f96d0dcc593619481b647a2))
* **ui:** add favicons and web manifest ([d0d8422](https://github.com/soerenschneider/taki/commit/d0d842215fe79792ec2f6d203560f3b5fd747858))


### Bug Fixes

* **deps:** bump deps to mitigate CVEs ([4719c06](https://github.com/soerenschneider/taki/commit/4719c0618fdc34a648d7a04f665b02b9b2bfcbab))


### Performance Improvements

* **downloads:** find card covers without reading tags ([a2b4cd2](https://github.com/soerenschneider/taki/commit/a2b4cd26a455077a0a0192775e88dbfca7746bf2))
* **downloads:** read each album once per page load ([42ccb13](https://github.com/soerenschneider/taki/commit/42ccb13c232d669cc5774b987c3ae9b0d4b9e202))

## [1.1.0](https://github.com/soerenschneider/taki/compare/v1.0.0...v1.1.0) (2026-11-28)


### Features

* serve taki under a base path ([9429f69](https://github.com/soerenschneider/taki/commit/9429f696de2ada70d3a9f4b6127397207bc5d4d7))
* serve taki under a base path ([6b0129a](https://github.com/soerenschneider/taki/commit/6b0129aba5075b8cbdf7c5dc0c7e07ded1303ff5))


### Bug Fixes

* log the real download path ([723d9d9](https://github.com/soerenschneider/taki/commit/723d9d9c6f95724c26e0f8159e7ab3961484f3b5))

## 1.0.0 (2026-11-28)


### Features

* build godeez into taki ([e30cbe1](https://github.com/soerenschneider/taki/commit/e30cbe151187def79e73edbc574d59b6b642494f))
* Built in godeez ([1138809](https://github.com/soerenschneider/taki/commit/1138809f160ca16c035099859254795c01aa8f07))
* save downloads for later while the ARL cannot download FLAC ([9b3c709](https://github.com/soerenschneider/taki/commit/9b3c709531759da537be9048a0a8ae010cc65290))

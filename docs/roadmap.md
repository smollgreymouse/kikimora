## Релиз Kikimora 1.5.0 и Leshy v0.6.2 — 2027-01-01

Leshy v0.6.2 (tag `v0.6.2`, commit
`dc81b7fd2e2b9e3a57940e1b078ddf140cb51cad`) опубликован в
`smollgreymouse/leshy`: `ipv4hint`/`ipv6hint` из HTTPS/SVCB-ответов теперь
маршрутизируются как A/AAAA, а `ipv6hint` вырезается для IPv4-only зон и
при отказе контроллера `family 6 is not ready for this role`. CI: Test
ubuntu/windows, Privileged netns, Integration Linux, Build ubuntu — success;
macOS x86_64 успешен на attempt 2. macOS aarch64 дважды отменён GitHub в
очереди (недоступность runner), поэтому ассеты релиза собраны из run
`53123651325` attempt 2: Linux x86_64/aarch64, Windows x64 installer+zip,
macOS x86_64 и `checksums.txt`; `macos-aarch64` не приложен.

Kikimora 1.5.0: пин `.github/managed-routing-companion.env` переведён на
`LESHY_REF=v0.6.2` / `LESHY_SHA=dc81b7fd…`, `linux/install.sh` ожидает
leshy 0.6.2. Source `30af9388a65aed9eb30f1157c02096f3797991e4`; Build
packages run `53124004443` — success. GitHub Release `1.5.0` опубликован
(latest): deb `5438b1f8…`, tar `a43eb97c…`, MSI `4ef3d708…`, zip
`879d54cb…`, плюс `SHA256SUMS` и `SHA256SUMS-windows`. На ubuntu2604
`.51` установлен релизный deb: build-info `source_sha=30af9388…`,
`leshy_sha=dc81b7f…`, `kikimora-core version 1.5.0`, `leshy 0.6.2`;
службы active, роль `frankfurt` Ready, DNS HTTPS `chatgpt.com` отдаёт
alpn и `ipv4hint 104.18.32.47` без `ipv6hint`, маршрут
`104.18.32.47 dev kk-frankfurt`; UI перезапущен на новом бинаре.

# Kikimora authoritative implementation roadmap — 2026-11-11

## Ubuntu G4, W6.6 и W6.7 на кандидате `2ecb3b2` — 2026-12-15

На Ubuntu `.51` проверен точный CI deb 1.5.0 с SHA-256
`4f299e97cf0124d66317ea45d1192fd7cf5ea3fed5c94b762c15f99cbcb63efd`,
source `2ecb3b2083462833e484b84cda03e093af6bee90`, Leshy
`5e8e5206e5b4392e77cc676325c5a5e5b9e84937`.

- G4 прошёл 7/7 с фактической сменой boot ID. Первый запуск
  config-written завис на ранней загрузке с kernel RCU stall. После сброса
  гостя проверка восстановления прошла, затем строка успешно повторена
  с обычной перезагрузкой.
- W6.6 прошёл fresh и post-reboot verify, четыре upgrade-режима, включая
  ожидаемый отказ неоднозначной миграции, и purge без ручной очистки
  пакетных каталогов.
- W6.7 прошёл `fresh`, `profiles`, `role-config`, `post-reboot on/off`
  в локальной GNOME/Wayland-сессии с двумя синтетическими AWG-пирами.
  Проверены строки 15–16, 19–21, 26 и рестарт строки 11. Проверка
  безопасной правки использовала поле display. Автозапуск проверен
  после двух отдельных перезагрузок.

Журналы и SHA-256 находятся в `/var/tmp/kikimora-accept-2ecb3b2`,
сводка в `08d1-execution-log.md`. После испытаний исходный пакет
и операторское состояние восстановлены из защищённой копии. GDM,
Core, Leshy и DNS активны, LAN route сохранён, тестовые namespace и NAT
удалены. Реальные VPN G2/G6/G7 не запускались. Порядок
R8A → R8B → R8C → P1R2 → X1R2 сохраняется, нативный C8R не начинать.

## Проверки без реального VPN — результат на `2ecb3b2`, 2026-12-15

Все десять GitHub Actions workflow прошли на одном исходном коммите
`2ecb3b2083462833e484b84cda03e093af6bee90`. Toad, Linux synthetic
managed-routing full, mode-transition crash, D1–D18 и selected-routes прошли.
Go unit/race, Desktop A/B/C на Linux/macOS/Windows, Qt 6.8.3 goldens,
ShellCheck, CLI, endpoint underlay, route parking, VPN profiles, Chrome и
Leshy DNS race также прошли. Синтетический AT-SPI autostart теперь запускается
в CI. Нативная оснастка Layer C для macOS/Windows использует тестовые
интерфейсы. Она не доказывает нативную маршрутизацию macOS.

Build packages проверил Linux fresh/upgrade, remove/purge, packaged start-limit,
Windows MSI/portable lifecycle, установленные Linux/Windows UI-наборы и
сверку кандидата. CI-манифест `candidate-identity` содержит SHA-256 deb,
tar.gz, MSI и zip, источник `2ecb3b2` и Leshy
`5e8e5206e5b4392e77cc676325c5a5e5b9e84937`. Идентичность и ссылки
на прогоны записаны в execution log. Пакеты остаются артефактами CI,
публикация релиза не выполнялась.

Открытые проверки без реального VPN сохраняются там, где нужен установленный
рабочий стол или настоящий reboot. GitHub-hosted runner не даёт перезагрузить
свой хост с продолжением job и не предоставляет локальную GNOME/Wayland-сессию.
G4 ранее прошёл 7/7 на `87a6d26`, на данном кандидате повтор не выполнен.
W6.6 прошёл hosted install/upgrade/remove/purge, но post-reboot verify свежей
установки не выполнен. W6.7, включая строки 15–16, 19–21, 26 и рестарт
строки 11, требует полного установленного GNOME/Wayland journey с локальным
AWG fixture. Windows hosted lifecycle пройден, фактический reboot этим
прогоном не подтверждён. G2/G6/G7 требуют реальных VPN и не запускались.

Лабораторная ВМ не использовалась. Архивы `/var/tmp/kikimora-r8b-*`
сохранить. Порядок R8A → R8B → R8C → P1R2 → X1R2 сохраняется,
нативный C8R не начинать.

## Desktop Layer C на Linux, macOS и Windows — 2026-12-15

На `d8b0865` Desktop CI `49519157530` прошёл обязательные наборы A/B/C
на Linux, macOS и Windows, а также сравнение эталонов Qt 6.8.3.
Для macOS и Windows добавлена оснастка нативных интерфейсов. Исправлены
ожидание готовности ядра при перезапуске и синхронизация действий UI.
На обеих платформах real-core matrix прошла 14 проверок без пропусков.
Это подтверждает синтетический UI Layer C. Нативное управляемое
маршрутизирование macOS и установленные системные сценарии этим прогоном
не подтверждены. Реальные VPN и лабораторная ВМ не использовались.

## Инвентарь незакрытых проверок без реальных VPN — 2026-12-15

### Закрытые синтетические ворота

На exact source cb8b20aee185bae936fe0801d9050d203cd3cbe4 hosted managed-routing сперва упал на строке 14 с Leshy v0.6.0: после потери IPv6 readiness Core продолжал отдавать закэшированный AAAA, потому что изменение family readiness не меняло publication generation. В Leshy исправлена инвалидация кэша зоны при изменении validation.families.ipv4/ipv6.ready независимо от generation; опубликованы commit 5e8e5206e5b4392e77cc676325c5a5e5b9e84937 и tag v0.6.1. Leshy CI run 49430317062 завершился success: Linux/macOS integration, Linux privileged netns, Linux/macOS/Windows unit, clippy/fmt и сборки прошли.

С новым Leshy обе версии tracked managed-leshy-routing-netns.sh прошли на Ubuntu .51, source cb8b20a: --suite hosted (строки 1, 1b, 2–11, 14–18) и --suite full (строки 1, 1b, 2–18, включая recovery 12–13 и checkpoint-рестарт 16). Full — все 19 нумерованных строк PASS, без FAIL. Harness SHA-256 47b379ce217c410f18815cef2121df7f41da96bb7f86486c00ac0bbe9a539f21; tagged Core 42cc775330bce3a68abed0bc9e7da96601826abffc23b5c709e54714335b761a; release Core ab0afa241c37e0beb2226dab6fdbe46cf8545bbcb0537cea200cabd0f4e0436c; ready-toad 6a28c1a4ec1ec53f920d89b9980fe14743557bb073cc739468076819dbe54aa3; Leshy ca3b402d1ebcb485a5bbc4b1ce076f4c164710171869dd03d63cad9bc6856d91; routeprobe 9da343ee7375709dac23636f3453a1311632653dff350fad6b989b88c4f421b9. Hosted log SHA-256 7ac0a246c37dc7c5dbad85553b5d6854bcbc09b87ef95389e040c19afe749f82; full log SHA-256 541253d14ae317cd993ed2c0111d35e6590102f0d98120dfa43965944d48e04a. После cleanup namespace отсутствует, Core/Leshy/DNS/GDM active, LAN default route 192.168.1.1 dev enp0s3 metric 100 сохранён.

В Toad CI run 49425670584 все синтетические protocol/interoperability, AWG2 attachment, route-parking, Windows package, Go unit/race и harness-contract jobs прошли; единственный отказ был managed-routing row 14 на старом pin. Новая проверка на VM зелёная; повтор Toad CI с pin v0.6.1 ожидает commit этого обновления.

Ubuntu `.51`, source cb8b20a, Qt 6.10.2: fixture-ready непривилегированный CTest получил 9/12; три Layer-C suite не смогли добавить endpoint route (`EPERM`/`operation not permitted`). Это подтвердило недостающий `CAP_NET_ADMIN` в Linux Desktop workflow, а не отказ продукта. Полный CTest с root прошёл 12/12; tracked `run-required-suites.sh` с root прошёл все 11 suite: 162 PASS, ноль FAIL/SKIP, плюс обязательный DPR2 повтор 15/15. CTest log SHA-256 `3dcc9fdc4a4ac2e1a5c5afc2f61fb937ba1925adf8f9a83869cbac5c90157c9b`, required log SHA-256 `061cdb474e1e6f5e447d95a9d2cd37a8d34be9779144f71d21bbb4d5a2158f90`. `.github/workflows/desktop-ui.yml` и W6.3 runbook теперь запускают Linux matrix с root; exact clean committed source и pinned Qt 6.8.3 всё ещё обязательны.

### Незакрытые проверки без реальных VPN

| Проверка | Состояние |
|---|---|
| R8B — Go unit/vet/race, mode-transition crash matrix, D1–D18 dual-profile matrix, selected-route kernel proof, G4 reboot matrix и packaged start-limit | GitHub Actions `49497349042` на `4dfb88d` прошёл синтетические Go, crash, dual-profile, selected-route и managed-routing проверки. Packaged start-limit прошёл в `49497388856`. Реальная перезагрузка G4 в hosted runner не выполнена. |
| W6.3 — Go source gates и lifecycle/recovery regression scopes | Toad CI `49499873179` на `4f38996` прошёл Linux/macOS/Windows unit/race и Linux synthetic suites. Добавлена проверка замены и отката конфигурации подключённой роли. |
| W6.3 — полный Desktop CTest и required-suite | На `d8b0865` Linux, macOS и Windows прошли обязательные наборы A/B/C в `49519157530`. Платформенная оснастка Layer C использует нативные интерфейсы. |
| W6.3 — release/integrated package contracts, `bash -n`, ShellCheck, `py_compile` | На `4dfb88d` Build packages `49497388856`, ShellCheck `49497408362` и acceptance-harness contracts прошли. Проверены Linux и Windows lifecycle, включая неоднозначное обновление и packaged start-limit. |
| W6.3/W6.5 — pinned Qt 6.8.3 golden compare, Desktop hosted matrix и exact-source hosted workflows | Golden compare и Desktop-матрица прошли в `49519157530`. Toad CI `49514916225` прошёл на `b23fac1`. Для заморозки требуется согласованный exact source всех workflows. |
| W6.4/W6.5 — source freeze 1.5.0 и неизменяемые hosted artifacts | Не начинать до полного W6.3; нужны exact SHA, CI run IDs, deb/tar/MSI/zip и сверка build-info/checksums. Это синтетическая/package проверка, VPN не нужен. |
| W6.6 — fresh install/purge и все требуемые upgrade/package/runtime rows на одном exact 1.5.0 candidate | Не начато; зависит от замороженного candidate. Перед purge сохранить требуемое состояние в защищённом месте; архивы /var/tmp/kikimora-r8b-* сохранить. |
| W6.7 — все 26 шагов установленного GNOME/Wayland journey с synthetic AWG fixture на том же candidate | Не начато; прежние run’ы на других пакетах не закрывают exact-candidate gate. |
| W6.8 — Windows package/lifecycle/U9e regressions на том же candidate | Не начато; прежний Windows CI на source cb8b20a не является exact 1.5.0 candidate evidence. |

W6.9 workstation canary требует реального provider config и отдельного оператора; текущий план запрещает запускать его на host workstation. W6.10 — публикация, а не acceptance-тест; до неё не переходить без завершения W6.6–W6.9.

### Проверки, которым нужны реальные VPN/provider inputs

R8B G2 требует доступный профиль OpenConnect и пароль; G6/G7 — реальный AWG handshake и tunnel-bound DNS/HTTPS. Профиль/fixture .local-vm-fixtures/ve-ad-tech на VM отсутствует, эти gates остаются NOT RUN и не выдаются за результат synthetic interop.

Очерёдность R8A -> R8B -> R8C -> P1R2 -> X1R2 сохраняется; native C8R не начинать.

## R8B latest exact-head update — 2026-12-14

На clean checkout 7e757a76095f465eeaf177ab2df3bdc9565725e7 Ubuntu .51 tracked managed-leshy-routing-netns.sh --suite full повторно прошёл все 16 строк (1, 1b, 2–18), RC=0. Harness SHA-256 403712436871c266ffa1c651606fd2bed46ef93b007bb7bffa6e62703179854e, log /var/tmp/kikimora-managed-full-7e757a7.log SHA-256 941000af11fb3320da1316b991dd1ab97b6772b8463cac3a7fcf42e546ff6d03. Cleanup оставил namespace отсутствующими, службы active и default route через 192.168.1.1 dev enp0s3 metric 100.

На том же exact checkout актуальный tracked packaged-core-start-limit-vm.sh завершился PASS через systemd-run: оба сценария дали ровно пять уникальных Core invocation, шестой запуск был отклонён. Harness SHA-256 43995245a14a76e06798caef9eb586c5c6a6f61dc034945cb8cff256b6773a4d; candidate .deb SHA-256 90079ad70218b2cae38419370fc583bfaa06c221e35f2c4abf43ff4041687e29; лог /var/tmp/kikimora-core-start-limit-7e757a7/run.log SHA-256 cf2cda42b8bb364cd1480c31742769f95fb424f959bd4313714e4fe636d07531. Candidate не устанавливался; состояние служб, конфигурации и LAN route восстановлено.

R8B остаётся открытым для live-provider G2/G6/G7: на Ubuntu .51 по-прежнему нет реального OpenConnect профиля и AWG handshake, локальный fixture .local-vm-fixtures/ve-ad-tech отсутствует. Эти ворота остаются NOT RUN; входные секреты в Git/чат не помещать. Архивы /var/tmp/kikimora-r8b-* сохранить; native C8R не начинать.

Read-only inventory подтверждённого protected W6 backup /var/tmp/kikimora-w6-20261207 нашёл только synthetic acceptance fixtures reboot-matrix и mode-transition; файлов OpenConnect или .secret нет. Содержимое профилей не читалось, backup не менялся.

Status: **MASTER EXECUTION ROADMAP / START HERE**

## R8B current status — R8A closed on exact source `1cdbe83` — 2026-12-14

На clean checkout exact HEAD 7e757a76095f465eeaf177ab2df3bdc9565725e7 Ubuntu .51 полный go test -p=1 -count=1 ./... завершился RC=0 (лог SHA-256 d4b8d46c271471b38db4665ce763852bbad451f514f7b0c2df7481f87053464c), go vet ./... — RC=0 (лог SHA-256 7e1cd69fab85528649b3c67810caed1f9db026f90623c7d226ea1477c93b6a46), go test -race -p=1 -count=1 ./... — RC=0 (лог SHA-256 b52b587d64619620f3fa2c0f8c9af4452f57cf042e52ec48994c2119008718b5). На том же source tagged mode-transition crash matrix прошёл 27/27 (RC=0), selected-routes kernel test — PASS (RC=0). После cleanup Core/Leshy/Leshy-DNS/GDM active, disposable namespaces отсутствуют, default route через 192.168.1.1 dev enp0s3 metric 100, root имел 2.3 GiB free. R8B остаётся открыт для managed-provider live G2/G6/G7.

Live-provider preflight Ubuntu .51: active profile default, only roles role-a and role-b, both protocol amneziawg2, Stopped and desired=false; OpenConnect role and local/guest ve-ad-tech fixture are absent. G2 requires the real OpenConnect profile and non-empty password; G6/G7 still require a real AWG handshake and tunnel-bound DNS/HTTPS. These rows remain unrun, not passed.

R8B exact-source проверки на `87a6d268658a965b49f8cdb88f51f34a98e1b555` прошли: `go test -p=1 -count=1 ./...`, `go vet ./...` и `go test -race -p=1 -count=1 ./...` вернули `RC=0`; race-log SHA-256 `14009099278239f4169848efeacd10d2a3637c058bfd9c15b858613e89970dbf`. Tracked `managed-leshy-routing-netns.sh --suite full` на Ubuntu `.51` завершился `RC=0`, 16 PASS для строк 1, 1b и 2–18; harness SHA-256 `403712436871c266ffa1c651606fd2bed46ef93b007bb7bffa6e62703179854e`, log SHA-256 `7c3a00f08c6e8706a8d84489d22b8d2b0b6228598ec7acfeeed09b923857b1f6`. Exact source tar SHA-256 `4904815fd9022785558797560f930f14e8c98f291ed368fc0e30f2867e0a731d`; tagged Core `a33bf28ba4d544ce628bddb3017cd12acb3f5769afca3c5c9afe36bb62fffde1`, Core `eea4a8c3a94ee2d244b4fe265a2dafd6dcd7539f89409e3229c9dbcb16a469df`, ready-toad `81b90877287630c3896a5f0bd053ff73d64c78c50ce40df45b9043594b95dc66`, routeprobe `8cccbca2a4f461b36f02bd2bd3ffd0f4842f1bd720cffcec8a08fb82fb5c30b1`, pinned Leshy `ab5b68411d73ca56cc14bb160e53e4fceb9fed7c1dafcdf1cef185b27014a17e`. Cleanup оставил Core/Leshy/Leshy-DNS/GDM active и default route через `192.168.1.1 dev enp0s3 metric 100`; пакет и VPN-профиль не менялись.

Tracked G4 reboot matrix `managed-reboot-matrix-vm.sh` на exact source `87a6d268658a965b49f8cdb88f51f34a98e1b555` прошёл 7/7: каждый prepare и verify `RC=0`, все семь actual reboot сменили boot ID, route/rule baseline совпал (`d19dbb7e8363fc38f52fd421f28136cb131c44e41132b7d390f6575a2685ff81`). Исправленный harness SHA-256 `0e7153197bd8f02c5888db5dc31d39203c8db99dad55ae6700c11bba7fbc5cfb`; полный manifest SHA-256 `643c9c1b9be31c682e85b23055f3850405fbf02eca3a61f5f73dc48f1b448ac0`. Проверка harness красная на принудительно неверном baseline и зелёная на сохранённом снимке. Подробности — audit §0.22 и execution log.

Tracked `packaged-core-start-limit-vm.sh` v6 прошёл на clean release build source `038440e73ac7de553e507e54b712af3fb0a93871` и pinned Leshy: оба случая rate-limit дали пять уникальных Core invocations и systemd отказал на шестом старте. Кандидат headless `.deb` SHA-256 `90079ad70218b2cae38419370fc583bfaa06c221e35f2c4abf43ff4041687e29`; harness SHA-256 `43995245a14a76e06798caef9eb586c5c6a6f61dc034945cb8cff256b6773a4d`; green log SHA-256 `9196e47991cb1e32f0ee703376a6ef1abd54b7cceee70a1b1d65f9f4288f5477`. Кандидат не устанавливался. Первый прогон обнаружил только нестабильный link ifindex в snapshot; нормализовано только числовое значение, остальные DNS/resolver поля сравниваются строго.

Tracked `selected-routes-netns.sh` прошёл на clean exact-head checkout `377aae5318d8705554accf168b6739cd673449de`: `TestManagedSelectedRoutesNetns` PASS, `RC=0`; harness SHA-256 `a3b95faec04048d5f319f67c74ce230b9e924c8f0f0576776a144eab3f3817d6`, log SHA-256 `485e19295b7ceafb86ce32fa84da74b905b4dbd22770ec98e6e20641feeccd6e`, test binary SHA-256 `4d50cf4f116d622c9cb2ad588246b67ca0dcf260ef6c2f110cf8011649b4ff0c`. Fixture namespace удалён; Core/Leshy/Leshy-DNS/GDM active, host default route прежний.

Полный managed-routing suite повторно подтвердил route/recovery строки на exact source; packaged start-limit также повторён актуальным tracked harness. R8B остаётся открыт для live-provider G2/G6/G7; `/var/tmp/kikimora-r8b-*` сохранить, нативный C8R не начинать.

На Ubuntu `.51` остаётся установлен exact package из source `1cdbe831dabbe51838bf5dff89a682327efdbfe2` и pinned Leshy `b87fea8d0145f9c5261b9854f8af2ac659fc0695`: deb SHA-256 `c8e4423add87bb650cf3e02fa4052f7aaa4ad4facf1867a144a73de980a1b0e4`, UI SHA-256 `b7b0a6e69cdae2fdc9d134345a63de7a2deac42960ded6ba25fa5802ab64d1cd`. `--phase profiles` прошёл rows 7–18 (57 PASS; harness SHA-256 `84f91dbeaff01df318b29e07fc62d2e84ad5c5deedc3c8b7441556aeb61b1268`). Tracked `--phase role-config` теперь завершился completion marker с 43 PASS и 0 FAIL на том же exact package; harness SHA-256 `b770b3bcb0a1526c0138ac26f2b733a614dd87da7e0853e53b55a82981312145`, VM log SHA-256 `de07329f3e33ad7d228e75f67072e3ee02b917aabbefdbd2a1922c0f8bbaf497`, steps SHA-256 `e12f6c905ebbcffb3eb96ac24b6d1dca1b113f5a6b998bb15c14828431a8dedd`. Detached runner did not persist a numeric shell RC; final marker is present, all checks logged PASS and no FAIL.

Rows 15–16 passed again: safe reload advanced the process generation and preserved endpoint/marker; one invalid display edit was rejected with the previous generation, Ready state and working marker intact. The harness now seeds missing fixture roles through the installed UI and ordinary Core startup because profiles row 17 removes them. Its first seed attempt exposed an uninitialized promotion counter (`role-config3.log`, SHA-256 `369d7570aa7f22eff462132a0b84ebc82ff5c0c261585b53ed35d8b42b45bf01`); the tracked driver initializes the counter and the next exact run completed. No live staged-import promotion was implemented.

The Recovering-owner DISCONNECT supplement passed with 15 live bypass routes: it drained the role to direct/Stopped, removed selected-route checkpoints, interface, endpoint rule and parks, then reconnect restored the marker. Row 19 restarted the UI without changing Core invocation. Rows 20–21 and restart scenario row 11 proved the requested Core restart, the same default owner Ready/desired afterwards, marker and host path preserved, and the already authorized UI alive and ready without re-enrolment. Row 26 DisconnectAll left every role Stopped/undesired and no Kikimora TUN, selected routes/checkpoints, endpoint rules, parked routes or update journal. Fixture teardown and accessible ProfileDrawer close passed. Steps include 43 PASS; UI journey SHA-256 `c633b23e526500b479df40e9e79bdac1a2fcb48d1078a487aa5bd93071ae4b41`, AT-SPI SHA-256 `b5473ce851d5071d375f80dc62532bef3bcf75612d17ee9fdf77c9a7dcde8594`. Core, Leshy, Leshy-DNS and GDM are active; final status is all-off with route authority ready.

The role-B `Ready` observation after return to `default` is valid because that profile contains both roles. Core-start promotion of staged imports is the reviewed 2026-12-09 contract. The one earlier 1m15s Leshy startup-gate timeout remains a package-install observation for later W6.6 candidate acceptance; it does not block the completed R8A source/installed gates.

Exact-source `go test -p=1 -count=1 ./...` passed (`RC=0`, log SHA-256 `b42e8ce438422005a05f6de8ff8e23f698e2bb7328dfc9411bc75d22d42a4db6`) and `go vet ./...` passed (`RC=0`, empty log SHA-256 `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`). The full suite includes profile commit/recovery and marker ambiguity cases, strict RoleZones/orphan validation, staged-add replay, retirement crash/retry, and selected-route handover regressions; installed phases verify role/config and route lifecycle end to end. This supersedes older statements that the two managed-retry tests were unresolved: both focused tests and the complete Go suite pass with isolated temporary bypass configuration.

### Historical status snapshot — R8B entry; superseded by exact-head results above

R8A is closed. Next execute R8B, then R8C -> P1R2 -> X1R2. Native C8R remains downstream and untouched. Остаются R8B recovery/route и live-provider OpenConnect G2/G6/G7; для загрузки OpenConnect fixture требуется пароль. G4 reboot и packaged start-limit пройдены; `/var/tmp/kikimora-r8b-*` сохранить. Do not delete `/var/tmp/kikimora-r8b-*` archives.

R8B first exact-source matrix passed on `1cdbe83`: `mode-transition-crash-vm.sh` returned `RC=0`, `PASS=27 FAIL=0` across nine enable and nine disable crash boundaries plus eight negative cases. The final route/rule baseline was unchanged; Core, Leshy, Leshy-DNS and GDM were active, route authority was ready, and the mode journal was absent after cleanup. Log SHA-256 `765a60d8812783a5a301a956454ebfa203176fdbf8a423d7193e0ef7cbe9e5fe`; tagged Core SHA-256 `6ed9bcc1ac76ae2c339254ea75d2a67225d63e36b62efdedab68bf3bd0b02738`; harness SHA-256 `bb1f7adc299c46ee644b3234253e9575d56bad5a280c20c414306cc4ea149c2b`. R8B remains open for its remaining exact-source matrices and live-provider acceptance.

R8B exact-source dual-profile D1–D18 прошёл на commit `87a6d268658a965b49f8cdb88f51f34a98e1b555`: `RC=0`, все D1–D18 PASS, включая обе ветки D16 и synthetic bypass в D18. До исправления красный прогон на `1cdbe83` прошёл D1–D5 и отказал на D6: explicit test reload использовал fixture Leshy из `/run`, а код сверял его с systemd `leshy.service` из `/etc`; API и rollback оба сообщили `service identity does not match the generated configuration`. В `87a6d26` fixture reload без systemd observer оставлен под закрытым transition fence, а production путь без custom hook сохраняет строгую service identity проверку. Regression и exact-source D1–D18 green; подробности в audit §0.20 и execution log. R8B остаётся открытым для остальных route/recovery/reboot/start-limit и real-provider gates.

Предыдущий статус exact `1174a10`:

## Предыдущий статус — exact `1174a10`: rows 7–16,18 green; row 17 red; stale-snapshot fix ещё не установлен — 2026-12-14

Exact package из source `1174a1062ad7a64b157eace481b52cc2f0d86ecc` и pinned Leshy `b87fea8d0145f9c5261b9854f8af2ac659fc0695` установлен на Ubuntu `.51`. Tracked `--phase profiles` прошёл rows 7–16 и 18; строка 17 опять завершилась на удалении `role-a` с unauthorized park для `185.125.190.100/32`. Route monitor подтвердил, что handover удалил exact unreachable parks до запроса удаления роли, а свежий `ip route` после отказа уже не видел их. Внецелевой `role-b` остался `Ready` после возврата на `default`; поведение записано для отдельного решения по профилям.

Изолирован stale-snapshot path: full audit мог дождаться per-role lock со снимком старше observation sequence и передать его planner’у после route event. Добавлен guard свежести sequence и regression `TestStaleParkSnapshotCannotQuarantineAfterRouteEvent`; test красный на исходном `1174a10`, зелёный после guard. Полные `internal/control`, `go test -p=1 -count=1 ./...` и `go vet ./...` на Ubuntu `.51` прошли. Source fix зафиксирован в этом change set; installed `1174a10` его ещё не содержит. Следом — exact release и installed `profiles` повтор, затем `role-config` для строк 19–21, 26 и restart row 11. Строка 17 не зачтена; R8A открыт. Порядок R8A -> R8B -> R8C -> P1R2 -> X1R2 сохраняется; native C8R не начинать.

## Предыдущий статус — exact candidate 6ca1ebc, profiles red на строке 14 — 2026-12-14

Кандидат source `6ca1ebc2ade1c57572ff4e30bca3bdf8c611611f` собран с pinned Leshy `b87fea8d0145f9c5261b9854f8af2ac659fc0695`, штатный release contract прошёл, exact deb (`4b54aed90b254484a4b16bf8d3b9a35e955a2dbe4b221eedbb6339df5536fe16`) установлен и проверен на Ubuntu `.51`. Tracked `--phase profiles` прошёл rows 7–13; row 14 завершился `RC=1` после switch в `profile-b`: role-b наблюдалась Ready, marker `peer-B` прошёл, но Leshy DNS A для `example.com` получил controller deny для `8.47.69.0/32` и `8.6.112.0/32` (`role-b generation 0 refused`). Строки 15–16, 17–21, 26 и restart row 11 на этом кандидате не начаты.

Коррелированное событие среды, причина отказа пока не доказана: в `02:10:06.732` IPv6 default route на `enp0s3` сменил metric `100 -> 20100`; Core обновил underlay epoch `1 -> 2` и запустил recovery роли B. Следующий шаг — диагностировать точный controller denial и повторить tracked acceptance при устойчивом underlay. Gates остаются строгими.

R8A ещё открыт. Дальше порядок `R8A -> R8B -> R8C -> P1R2 -> X1R2`; нативный C8R не начинать. Review 2026-12-09 считает live продвижение staged-import рассмотренным контрактом, а не дефектом продукта; архивы `/var/tmp/kikimora-r8b-*` сохранены.

Текущая ветка `codex/kikimora-r8a-ubuntu-acceptance`. Acceptance evidence и
следующие действия зафиксированы в `docs/toad-steps/08d1-execution-log.md`.

Предыдущий exact candidate из source `365d638` (supplemental harness `86301bf`)
прошёл tracked `--phase role-config`: 36 PASS, включая строки 15–16, 19–21,
26 и restart-сценарий строки 11. Дополнительный tracked AT-SPI шаг проверил
доступную кнопку закрытия ProfileDrawer. Это сохранённое evidence относится
к тому кандидату, не к текущему source `3849`.

Кнопка ProfileDrawer закрыла свой дефект: новый accessibility test был красным
до QML-правки (`close` отсутствует), затем `ui-accessibility-test` прошёл
15/15, а `ui-behavior-test` — 48/48. Evidence exact installed run:
`/var/tmp/kikimora-365d638-profileclose-artifacts-2/`; VM log
`/var/tmp/kikimora-365d638-role-config-profileclose2.log`, steps
`role-config-steps.log` SHA-256
`e5bb45e0d4aaacf0ae96a2a58d5335a60c44221f1e8d545976bbc9566c219244`, UI
journey SHA-256 `ea0819bcc96aebb52f5524d1ab7c98473bcc05bbd87173f475e935f54739f6d9`,
AT-SPI steps SHA-256
`2c1abef859084eab038c4269f107144c7426d330ab42014c1989dd26deffed42`.
Tracked VM harness SHA-256
`ab4b818c018216733ecf3c36a392e18d95d3c904264b3e8fc92029e167cee82b`; installed
driver logged `profile-drawer-close: ok=true`. Архивы
`/var/tmp/kikimora-r8b-*` не тронуты.

Для отказа `DISCONNECT` на Recovering-роли добавлен regression
`TestDisconnectDefaultRoleDrainsRecoveringOwnerWithoutPublication`. Он был
красным на прежнем коде с `no verified zone publication`, затем прошёл после
узкого разрешения прямого drain по сохранённой настроенной zone identity и
точному selected-route journal. Полный `go test -count=1 ./internal/control`
на Ubuntu прошёл (59.030 s, log SHA-256
`e63d2617a3fe265edafbd7de0bc689b9f6e6a092b7bb6049d1b5fc92f7b2a91f`). Эти
source-тесты подтверждают исправление, но не закрывают установленную приёмку.
Candidate из source `3849b386a9d6d8cb26e266ccf2968c7c2e9257f5`
собран штатным packaging script с Leshy `b87fea8d`; deb SHA-256
`8a93ed6e33a93190a2531101b47b35523d79bb9852dd5f243ccb4934069f4d0e`, tar
`ed007fb7abf14d6ef4fa400a56735578bcd329f6d48bd6c4c5438d0f6c7406f0`, UI
`b06e2a167584ac5018043ff844c0730fba5e47f05e0fbd416e9f3bd1c289c1e3`.
Integrated release contract PASS. `go test -p=1 -count=1 ./...` и
`go vet ./...` на Ubuntu завершились с `RC=0` (лог SHA-256
`dd82639e637ada3eb6a6fb00d658a55b633beeb1d40b47c095cabe051e781bb3`).
Пакет установлен с `dpkg --verify kikimora` чистым; первая попытка apt
configure получила `RC=100`, потому что systemd Core startup barrier истёк на
75 s. `dpkg --configure -a` затем завершился успешно. Текущий status: Core,
Leshy и GDM active, route authority ready; role-a остаётся default owner в
Recovering с desired=true, `kikimora-leshy-dns.service` failed на upstream
`example.org` SERVFAIL при выключенном peer. Checkpoint-файлы selected-routes
и parked unreachable rows отсутствуют; TUN и endpoint rule остаются.
Tracked role-config harness запущен: строки 15–16 прошли на exact candidate
3849. Первый supplemental прогон завершился с RC=1, потому что ожидал
Recovering не дольше 60 s; после таймаута роль наблюдалась в Recovering с
publication=false и 15 активными selected routes. AWG2 намеренно считает
handshake свежим до 180 s (`REJECT_AFTER_TIME`), поэтому увеличено только окно
ожидания до 210 s; критерии Recovering/publication/route ownership не менялись.
Обновлённый tracked harness прошёл `bash -n` на Ubuntu; SHA-256
`b1b6a066f6a364ba3a1bbec462256717d4c5cc76a494d8986d7d2f365714bdb0`.
Во втором exact прогоне safe reload дошёл до Ready, сохранил endpoint и marker,
Прогон `a4f0336` остановился на row 15 host path guard; следующий прогон
`f45d2af` прошёл row 15, затем остановился на том же guard после rejected edit
row 16. Добавлена запись baseline/current, после чего следующий exact прогон
`b3fb662` прошёл rows 15–16, supplemental Recovering-owner DISCONNECT и row 19.
На row 20 guard отказал при смене default metric `20100 -> 100`; gateway,
interface и source не менялись. В тот же момент NetworkManager записал
`CONNECTED_GLOBAL`, а netlink monitor увидел add metric 100 и delete metric
20100; при последующем `CONNECTED_SITE` маршрут снова был metric 20100. Это
сильное свидетельство динамического NetworkManager connectivity update, но
acceptance gate остаётся строгим и row 20 пока красный. Rows 21/26 не начаты.
Log SHA-256 `b8907850cdf0dbd9555ddb020b9ff2d6205a07aed86a9114a7372428ad078cd6`,
steps `05f589c85b8bf70bd63f236e0c1dc8169990a376795ba05a558477cae8c6a480`,
monitor `544364f4e86c127fcff63f19b723fd7627577f5cc26e673283b13f48640ef460`.

R8A остаётся открытым. Возврат на `default` оставляет роль B Ready, поскольку
default-профиль включает все роли; это не подтверждённое нарушение границы
профиля. Установленный candidate до исправления отказал на DISCONNECT для
Recovering-роли с умершими peers; regression и full Go suite зелёные на source
3849, installed UI scenario ещё не пройден. Park-row quarantine trigger
не изолирован; Leshy/Core startup gate истёк на 1m15s при повторной установке.
Два control-теста,
ранее падавшие из-за чтения системного
`/etc/kikimora/leshy/bypass.conf` в изолированной фикстуре, теперь используют
собственный временный bypass-файл; оба теста, полный `internal/control`, весь
`go test ./...` и `go vet ./...` прошли на Ubuntu. Подробности и SHA логов — в
продолжении аудита и execution log. Строки 12–14, 17 и 18 в последний раз
прошли на `ec1506c`; их нужно пересчитать вместе с остальными R8A gates на
одном exact candidate. Порядок R8A -> R8B -> R8C -> P1R2 -> X1R2 -> native C8R
сохраняется; нативный C8R не начинать.

Текущий этап — R8A, ветка `codex/kikimora-r8a-ubuntu-acceptance`. Порядок:
R8A -> R8B -> R8C -> P1R2 -> X1R2 -> native C8R; нативный C8R не начинать.

Текущий этап — R8A, ветка `codex/kikimora-r8a-ubuntu-acceptance`. Порядок:
R8A -> R8B -> R8C -> P1R2 -> X1R2 -> native C8R; нативный C8R не начинать.
Кандидат из `7ac873f` установлен на Ubuntu `.51` и проверен: deb SHA-256
`24f49617f14c95e912fc67e5fd1461f27e178604e3a95eb55fccf9e30a690d19`,
`build-info.source_sha=7ac873f06400ae2fefcbb9c1bdf76be6c71198c8`, UI SHA-256
`5f489e3e0a15209d3273a1a74a709371c117739eeb209792929e4742b12911b7`.
Предыдущая попытка с тем же аргументом `--candidate` не была exact-candidate
проверкой: в системе оставался пакет от `4d45ed9`, а harness сверял только
версию `1.5.0`. После этого harness получил сравнение установленных Core,
UI и build-info с payload переданного пакета.

Review от 2026-12-09 классифицировал продвижение live staged-import при
старте Core как рассмотренный контракт, а не дефект продукта.

Для fresh all-off StopRequest добавлены recovery fixes `8272597` и
`3a731c8`: восстановленный checkpoint-owned bypass entry/park разрешено
дренировать только после проверки durable all-off запроса; его startup
blocker снимается только после доказательства пустых routes/checkpoints и
перед выдачей Leshy reload permit. Посторонний bypass blocker по-прежнему
останавливает recovery. Focused recovery-тесты и `go vet ./...` прошли на
Ubuntu .51. `go test ./...` оставил только два ранее известные отказа:
`TestManagedProcessExitReplaysSameReservationOnLatestUsableUnderlay` и
`TestDisconnectBeforeManagedProcessExitHandoffPreventsReplay`.

Красный installed-кандидат 65ee762 (deb SHA-256
c6b3f2a2315477fd7b6b4eddc147a95ac1bbac262354c34cfda678b0db16959b, pinned
Leshy `b87fea8d`, UI SHA-256 `ee17fe8b…`) прошёл удаление старого
checkpoint-owned route/park, затем отказал на проверке startup all-off
reload permit: оставался восстановленный bypass transition. Исправление
3a731c8 переносит снятие только checkpoint-derived blockers на время после
route/checkpoint proof и до Leshy reload. Exact candidate `6e52a9f` (deb
SHA-256 `deed9588261d0686b0cf078bf29518f74b5a97e75b82de74f03da702ae80d907`)
после фикса `3a731c8` прошёл startup recovery на ВМ: Core, Leshy и DNS active,
`startup_ready=true`, `route_authority_ready=true`, обе роли Stopped/undesired,
StopRequest и связанный role-update journal завершены кодом продукта.

На exact кандидате `7ac873f` строка 15 прошла: Apply поменял display через
безопасную перезагрузку, поколение процесса выросло, endpoint сохранился,
роль вернулась в Ready, маркер `peer-A` прошёл по туннелю, default route и LAN
остались прежними. Попытка строки 16 остановилась в UI-драйвере: Core показал
видимый отказ `1 field(s) are invalid`, но драйвер распознавал только текст
про whitespace/«пробел». По snapshot роль осталась Ready с прежним после
строки 15 display и тем же поколением; `route_authority_ready=true`, default
всё ещё принадлежал role-a, role-update journal отсутствовал. Постпроверка
маркером после отказа в этой попытке не выполнялась. Исправление драйвера
распознаёт новое явное сообщение о field validation; зелёное повторение
строки 16 ещё требуется. Новая проверка harness побайтно сверяет Core, UI и
build-info с exact `.deb`. На exact кандидате ещё не выполнялись строки
19-21, 26 и restart-сценарий строки 11.

VM доступна через `scripts/lab/vm.py` на `192.168.1.51`. VDI имеет ёмкость
26052 MB после увеличения на 5 GiB; внутри `/dev/sda2` ext4 `/` — 25 GiB,
занято 19 GiB, свободно 5.5 GiB. После продуктового all-off recovery и
установки exact-кандидата GDM, Core, Leshy и Leshy-DNS active; обе роли
остановлены до acceptance. EXIT cleanup красного прогона погасил UI и fixture,
сетевых остатков нет. Архивы `/var/tmp/kikimora-r8b-*` и журналы приложения
не удалялись и вручную не правились.

Незавершёнными остаются строка 16, строки 19-21, 26 и restart-сценарий
строки 11; переключение профиля оставляет внецелевые роли Ready — решение
по ожидаемому состоянию этой роли требуется. У ProfileDrawer
нет доступной кнопки закрытия; первый запуск Core задерживался на Leshy
startup gate 1m15s; DISCONNECT отказывает на Recovering с умершими пирами;
park-row quarantine trigger не изолирован. Два теста
`TestManagedProcessExitReplaysSameReservationOnLatestUsableUnderlay` и
`TestDisconnectBeforeManagedProcessExitHandoffPreventsReplay` падают и до,
и после изменений; причина не найдена. После R8A продолжить R8B -> R8C ->
P1R2 -> X1R2; native C8R оставить последующим этапом.

### Historical status before VM recovery

#### Прежний статус до восстановления ВМ — 2026-12-13

В `014d669` исправлена зависимость видимости редактора роли от capability:
тест на отзыв и повторное получение capability красный до исправления и
зелёный после него. На установленном кандидате `014d669` запрос Apply дошёл
до Core, но перезагрузка роли завершилась ошибкой: старый Toad продолжал
держать TUN, а замена получила `TUNSETIFF: device or resource busy`.
В `0be50c3` исправлен порядок остановки; два точечных Go-теста проверяют
остановку до запуска замены и запрет запуска при ошибке остановки.

В `50d4ab8` добавлены crash-safe восстановление сохранённого
`rollback_unproven`, исправление драйвера (поля и Apply берутся только из
активной панели роли) и возобновляемая установленная приёмка строк 15–16,
19–21, 26 и рестарта строки 11. Сфокусированные тесты восстановления и
перезагрузки роли прошли на изолированной Ubuntu-сборке; восемь тестов
`scripts/lab/vm.py` прошли локально. Кандидат `50d4ab8` на ВМ не установлен.

После исправления диагностики helper соединение с Ubuntu `.51` стабильно
закрывается до SSH-баннера (`No existing session`); установленные прогоны
строк 15–16, 19–21, 26 и рестарта строки 11 не запускались. Не считать их
зелёными. Неизменённый `rollback_unproven` и undo-образ остаются на ВМ.

Полная приёмка строк 15–16 ещё не прошла. После неудачного rollback на ВМ
`.51` сохранён журнал `role-config-update.json` в фазе `rollback_unproven`;
Core отказывается стартовать, пакет `0be50c3` остался half-configured. Не
удалять и не переводить журнал в доказанную фазу без соответствующего
доказательства. Строки 19–21, 26 и сценарий рестарта строки 11 остаются
открытыми. Подробности и пути журналов — в execution log и audit packet.

## CURRENT STAGE STATUS — 1.4.0 LINUX DESKTOP PRODUCTION ACCEPTANCE REVOKED — 2026-11-27

The previously recorded 2026-11-25 production publication/acceptance remains
historical evidence for the gates that were actually run, but it is **not a
current production-readiness verdict**. A clean install on the real Ubuntu
GNOME/Wayland desktop host first exposed five obvious installed-desktop defects.
A source-level end-to-end journey audit then followed the actual product path
install -> first run -> profile/role creation -> connect/disconnect -> default
routing/profile switch -> maintenance -> restart/recovery and found broader
contract and acceptance gaps.

**Do not recommend/install 1.4.0 as the production Linux desktop client.**
Production acceptance may be restored only after the W0-W6 remediation packet
is executed and both the old safety gates and the new real installed-desktop
journey gate are green on the same artifact SHA.

Latest R8A continuation (2026-12-12): the W6.7 journey is driven through
row 11 and row 18 on Ubuntu `.51` against the local AWG fixture. The fixture
payloads carry `AllowedIPs = 0.0.0.0/0`, so a public name returns the peer's
marker; DNS integration is opt-in (`kk dns enable`). The W6.7 profile rows
have a tracked harness since `79a7bc1` (`--phase profiles`). On `.51`, on the
package built from `a3deca56` (deb `93b205b9...`), the phase is green end to
end for the first time: rows 7-11 and 18 pass through the real UI (import,
CONNECT, marker by address, the role as default with `peer-A` by name,
DISCONNECT releasing the default, removal of the stopped non-owner role) with
25 checks, including the finalizing start and the no-leftover assertions.
Defect 3 is fixed (`b5c50da`, `a3deca5`): a default-route transition without
a handover journal - the previous owner holds no bypass record, or there is no
previous owner - now reloads Leshy on a permit bound to the live transition;
before, the startup gate refused the ordinary reload, the rollback failed the
same way and the policy authority was quarantined until the next core start.
`d6f624c` was an incomplete first fix for it and is superseded. The phase is
green with one logged product gap and known limits: a live import is promoted
only by a core start; a live removal stops at `resources_clean` and is
finalized by the next core start; a refused retirement leaves half a role and
a quarantine that zero records cannot clear, and the park row that triggered
it is not isolated; a default-route change while the core is starting is not
covered. Rows 11 in its restart scenario and 12-21 and 26 remain open, and two
desktop gaps are recorded (no action for system DNS; managed startup
likewise). R8A remains the cursor.
Latest R8A continuation (2026-12-13, branch `codex/kikimora-r8a-ubuntu-acceptance`,
head `fd59b09`): the profiles phase was extended and passed on Ubuntu `.51`
using the candidate from `ec1506c` (deb SHA-256
`c34fa4c64934731590ad4da459bdc48d485462c15ced08fcae1434e1f9f13c4c`, UI
`/usr/bin/kikimora-ui` SHA-256 `62a599f5…`, built from the same commit).
`sudo bash /var/tmp/vm-run-profiles6.sh` returned `HARNESS_RC=0`, 45 PASS;
rows 12-14, 17 and 18 pass. Row 18 proves removal through the UI; rows 12-14
prove profile switching and UI rename/display behavior. See the 2026-12-13
continuation in the audit packet and execution log for scope and open items.
The phrase “live import is promoted only by a core start” is retained as the
reviewed contract from 2026-12-09, not a product defect. The remaining
decision is that switching profiles leaves roles outside the target profile
untouched (the second role remains Ready after returning to `default`). The
ProfileDrawer has no accessible close button. First package installation did
not start Core on its first attempt because the Leshy startup gate timed out
at 1m15s. DISCONNECT refuses roles in Recovering with dead peers. The park-row
quarantine trigger is not isolated. Rows 15-16, 19-21 and 26, plus row 11's
restart scenario, have not started. Two tests,
`TestManagedProcessExitReplaysSameReservationOnLatestUsableUnderlay` and
`TestDisconnectBeforeManagedProcessExitHandoffPreventsReplay`, fail both on
the pre-edit commit and current code; their cause remains unknown. R8A remains
the cursor; native C8R remains downstream of R8B -> R8C -> P1R2 -> X1R2.
Latest R8A continuation (2026-12-14, branch `codex/kikimora-r8a-ubuntu-acceptance`,
head `86301bf`): `ProfileDrawer` gained a named accessible close button in
`365d638`, with a regression test and installed driver update. The Qt test was
red before the QML change and green afterward: `ui-accessibility-test` 15/15,
`ui-behavior-test` 48/48. Exact release source `365d638` (deb SHA-256
`de706e59032fa5d75b800ab07a39627a5406acfd34c5698929f2a26c96f57c23`, pinned
Leshy `b87fea8d0145f9c5261b9854f8af2ac659fc0695`) passed tracked
`--phase role-config`, 36 PASS, including a supplemental AT-SPI open/close of
ProfileDrawer on the installed Wayland UI. Rows 15-16, 19-21, 26 and row 11's
restart scenario were green on this artifact. Rows 12-14, 17 and 18 still need
reconciliation on an exact candidate; other open R8A findings remain in the
current status above and the audit packet.
Latest R8A continuation (2026-12-09): `CreateOpenConnectTunnel → ok` durably
stages a managed role; Core promotes it at startup, so the prior harness's
immediate-snapshot assertion was wrong. After Asa's review and fresh user
authorization, one Core start on standard package paths promoted the existing
operation `feef5975322bd0ebb032baf213b9b94e` without another Create call or the
temporary DNS topology. The staged add cleared, the disconnected
`codex-r8a-retirement-smoke` role appeared with `desired=false`, and its managed
zone was committed once. Core and Leshy are active; `NRestarts=0`; Leshy's startup
barrier passed. The recorded profile/routes/DNS/Leshy-config/AWG baseline matches,
system DNS remains disabled, and the original `Restart=on-failure` policy was
restored without another restart. The independent retirement acceptance has not
run. Asa reviewed the corrected tracked harness: it verifies staged
journal/TOML/marker state, promotes at a separate controlled startup, guards
durable profile/default/stop operations, compares protected state while excluding
only the synthetic password file, and does not retry failed restoration. Final
`py_compile` passed on Ubuntu `.51`. The installed synthetic role is still present,
so the harness's clean-run preflight correctly refuses another run; retirement
acceptance remains open. R8A and Ubuntu production readiness remain open; see the
latest continuation in
`docs/toad-steps/08d1-post-c709710-pre-c8r-audit-2026-11-17.md`.

Exact-current-tree Go acceptance (2026-12-10): the implementation head is branch
`codex/kikimora-r8a-ubuntu-acceptance` at
`51dbd5537adf0728ffc324f0a1721772c6d0f244`; `master` at `bfcee05` carries the
staged-add tests but not `managed_role_lifecycle.go`/`managed_role_retirement.go`,
so the branch, not `master`, is the tree to test. On Ubuntu `.51` the exported
tree passed `go build ./...`, `go vet ./...`, `go test -p=1 -count=1 ./...` and
`go test -race ./internal/control`, and the focused lifecycle/retirement
selection passed 14 tests including the nine-cutpoint
`TestManagedRoleRetirementCrashRestartMatrix`. Log SHA-256 values are in the
audit packet. This is Go source acceptance only: the Qt suites, the tracked
managed-Leshy netns harness, installed-systemd retirement replay and
candidate packaging were not rerun. R8A stays current; installed-systemd
retirement replay was then run separately (next paragraph).

Installed-systemd retirement replay (2026-12-10): the tracked harness passed
end-to-end on Ubuntu `.51` against the installed `1.4.0+diag.20261209.1`
package. A synthetic managed OpenConnect role was staged, promoted by one
controlled Core start, removed while a temporary `RefuseManualStop` made the
Leshy restart fail (durable `resources_clean` tombstone, removal operation
`39cb0614e19651552b9676ecfc603723`), and replayed by one controlled Core start
whose single queued Leshy job passed `wait-leshy-startup`. The role, its TOML,
password, routing list and tombstone are gone; the committed marker keeps
`fra-amnwg` with the same activation `548e7d0c9b13e0d45b1266a7c413df86` and
generation 1; Core and Leshy are active with `NRestarts=0` and the packaged
`Restart=on-failure` policy restored without another restart. Two harness bugs
were fixed before the PASS: dependency equality no longer depends on the order
systemd prints after a daemon-reload, and the temporary config rewrite handles
the multi-line `default_upstream` array. Evidence and log SHA-256 values are in
the audit packet. Scope: the installed package was built from base `bfcee05`
plus snapshot `ce863c8faf96accd60f80a8e3f968467f5c366e19d0b9e7c6b2e5fff0e0e4eec`,
not from the current branch tip, so exact-candidate packaging acceptance remains open.
The Qt suites were then closed on the exact tree (next paragraph).

Desktop UI suites (2026-12-10): the tracked `desktop/tests/run-required-suites.sh`
passed all eleven required suites and the 12-test CTest matrix at `100% tests
passed`, plus the high-DPI accessibility lane, on Qt 6.10.2 against the
`desktop/tests/golden/linux-6.10.2` references, on the same exact tree.
The run found a harness defect rather than a product regression: the
`settings-diagnostics-*` references embed the blessing user's home path
(`/home/<user>/.config/autostart/kikimora.desktop`), so the pixel gate passes
only for that account. Details, evidence and options are in the audit packet;
the pinned 6.8.3 lane cannot be re-blessed without a 6.8.3 host, so the fix needs
an owner decision.

Exact 1.5.0 candidate (2026-12-10): `VERSION` moved to `1.5.0` (`b9a4ab5`,
`chore(release): prepare Kikimora 1.5.0`) because the supported version path is
the `VERSION` file and every roadmap reference names the 1.5.0 candidate;
`linux/install.sh` keeps a hand-maintained copy of the version plus its help
banner, so both moved together. A release package was then built from that frozen
SHA in a clean checkout on `.51` (`kikimora_1.5.0_amd64.deb`
`9d8c9d11...`, tar `cc4d46de...`, `SHA256SUMS` verified) with
`build-info.json` reading `source_sha b9a4ab54`, `leshy_sha b87fea8d`,
`build_type release`. The previous diagnostic build was restored from its
`dpkg-repack` recovery package and the candidate installed over it as a true
upgrade (`1.4.0+diag.20261209.1` -> `1.5.0`, `UPGRADE_RC=0`); installed
`kikimora-core` bytes equal the `.deb` payload, `kikimora-core version` reports
`1.5.0`, all three units are active with `NRestarts=0`, Core is `Ready`, roles,
Leshy config, marker activation and route state are unchanged. On that exact
installed candidate the tracked installed-systemd retirement proof then passed
(`operation_id=4135cc4da4e84f755bc2e97c98c2abe2`, `leshy_job=27323`), leaving no
lifecycle record, no synthetic role and no synthetic secret.

Two harness fixes were needed for the candidate run and are recorded in the
audit packet: the acceptance pinned `1.4.0+diag.20261209.1` in
`EXPECTED_VERSION` and was re-pinned to `1.5.0` (`76a928e`), and its temporary
`Restart=no` dropin now also sets `StartLimitIntervalSec=0` because the proof
restarts units faster than systemd's default start limit allows (`84e37d6`).
An aborted run leaves runtime dropins under `/run/systemd/system` and the DNS
stub on `127.0.0.1:15354`; both must be cleared and `systemctl daemon-reload`
run before a retry.

Package lifecycle (2026-12-10), on `ubuntu2604` (`.51`) against the exact 1.5.0
candidate:

- **Install and upgrade.** The candidate that W6.6/W6.7 accept is the integrated
  build `kikimora_1.5.0_amd64.deb` (`1037f396...` after the accessibility fix
  below, source `dacf060...`, `KIKIMORA_REQUIRE_UI=1`, `/usr/bin/kikimora-ui`
  inside), not the console-only package. The sanctioned path `.12 -> 1.5.0`
  upgraded with `dpkg -i` at `UPGRADE_RC=0`: installed core equals the payload,
  `kikimora-core version` reads 1.5.0, units active with `NRestarts=0`, Core
  Ready, one generation.
- **Purge.** `apt-get purge -y kikimora` reduced 84 package entries to 26, and
  every survivor is a shared parent directory owned by another package. `/etc/
  kikimora` (including the operator's VPN profiles), `/var/lib/kikimora`, `/run/
  kikimora`, all three units, the CLI links and `kikimora.desktop` are gone.
  Residue: the `kikimora` system user and group (uid/gid 970) survive, because
  `postrm` ships no `userdel`/`groupdel`. Recorded as a finding, not accepted
  silently: purge either deletes the account or the acceptance states that it
  remains. A pre-purge snapshot (`kikimora-pre-purge-20261210174759`) keeps the
  operator data recoverable.

W6.7 installed journey (2026-12-10): the first-run and autostart rows of the
26-step journey now pass end to end on that candidate, through accessible UI
controls only:

- **fresh** (`harness e3429642...`, log `040c4e6b...`): 10/10 AT-SPI steps green,
  `verdict: first_run_authorized` - the installed desktop entry launched by
  GNOME in the active Wayland session, one polkit authorization, the same UI
  process reconnecting to a Ready core with zero roles, and autostart enabled
  through the Settings tab. Covers journey rows 1-6 and 25.
- **post-reboot on** (`harness f8485501...`, log `90534a31...`): after a real
  reboot GNOME launched the UI from the persisted entry, and the same accessible
  control disabled autostart.
- **post-reboot off** (`harness f8485501...`, log `21ad0de2...`): after the next
  reboot no UI started, and the entry is gone from the user's autostart
  directory. Covers rows 24-25 in the reverse direction.

Three defects blocked this and were fixed rather than worked around:

- **Product, accessibility** (`dacf060`): the navigation tabs declared role
  `PageTab`, for which Qt's bridge provides no press action, so an assistive
  client could focus the Settings tab but never activate it. `KBottomNav` now
  binds `Accessible.onPressAction` (the documented mechanism, older than the
  6.8.3 pin, so the pin is untouched) and
  `AccessibilityUiTest::bottomNavigationTabsExposeAPressAction` presses the tab
  through `QAccessibleActionInterface` and requires the selection to change.
- **Harness, wrong role assumption** (`1e5cfc5`): the autostart rows required
  role `push button`; the dumped live tree shows Qt reports every QML `Button`
  as `button` and no node in the frame carries `push button`. The steps now
  accept both spellings while still requiring the exact state name, the press
  action and the observed state transition.
- **Harness, reinstall during observation** (`5591737`): the post-reboot row
  reinstalled the package after GNOME had launched the UI from it, so the
  running process reported `/usr/bin/kikimora-ui (deleted)`. The fresh phase
  installs; the post-reboot row now requires the installed version and
  `dpkg --verify` cleanliness instead of mutating the system it observes.

W6.7 is still not complete. Rows 7-18 (profile A and B, native AWG fixture
import, role lifecycle, connect/Ready, default selection, A<->B switching with
the protected handover, safe-reload edit, one rejected edit, live role removal,
profile rename and removal), rows 19-21 (UI restart, core restart, re-authorized
reconnect without re-enrolment) and row 26 (final DisconnectAll with no owned
selected routes left) need a journey phase that drives the GUI against the
isolated AWG reference-peer fixture. That phase does not exist yet, so R8A
remains the cursor.
The managed-Leshy netns rows were then closed on the exact tree (next
paragraph).

Managed-Leshy netns full suite on the exact tree (2026-12-10): the tracked
`linux/tests/toad/managed-leshy-routing-netns.sh --suite full` passed every
§20.3 row (1, 1b and 2-18) in one run against binaries built from branch tip
`51dbd5537adf0728ffc324f0a1721772c6d0f244`. The harness recorded that source
SHA itself (`VM_ACCEPTANCE_SOURCE_SHA`), its own SHA-256
`403712436871c266ffa1c651606fd2bed46ef93b007bb7bffa6e62703179854e` (identical to
the earlier accepted harness) and every binary hash. Leshy came from the
installed package (`/usr/local/bin/leshy`, sha256
`ab5b68411d73ca56cc14bb160e53e4fceb9fed7c1dafcdf1cef185b27014a17e`): the fork
tag `v0.6.0` (`b87fea8`) publishes no binary, its Release workflow run failed,
and the fork's releases stop at `v0.5.2`. Run log SHA-256
`06b508111822aac81a660fd94c25ee6853ac4cb0108d1eabd3215f2a2f6cba90`. No
namespace, fixture or service state was left behind; Core and Leshy stayed
active. The Qt desktop suites, exact-candidate packaging and production DNS
acceptance remain open, and R8A remains the cursor.

Authoritative reopened packets:

~~~text
docs/toad-steps/09e-linux-installed-desktop-defects-2026-11-27.md
    first real-host defects (LUI-1..LUI-5)

docs/toad-steps/09f-linux-desktop-user-journey-audit-2026-11-27.md
    authoritative deep journey audit
    JRN findings + historical-GREEN regression matrix
    strong S-* invariants that must not regress

docs/toad-steps/09g-linux-desktop-execution-plans.md
    authoritative executor index for W0-W6
    concrete files/functions/APIs/lock order/commit points/tests
    executor follows 09g-w0 ... 09g-w6 in order without redesign

09G execution status (2026-11-27): W0 DONE (evidence:
    docs/toad-steps/09g-execution-log.md). W0.1 reclassified
    guest-run-suites as the installed-core component lane. W0.2 added the
    real installed desktop journey (linux/tests/toad/
    installed-desktop-journey-vm.sh + desktop/tests/
    installed_desktop_journey.py): on ubuntu2604 the packaged
    /usr/bin/kikimora-ui launches through gtk-launch in the real
    GNOME Wayland session in both fresh and post-reboot phases and the
    fresh journey pins first_run_unusable (exit nonzero) — the 1.4.0
    first-run defect is exposed, not prepared away; the integrated deb now
    carries build-info.json provenance (source_sha + pinned leshy_sha,
    asserted by test_integrated_release_packaging.sh). W0.3 added the
    shared FakeCore/RealCore semantic contract
    (desktop/tests/CoreSemanticContractTest.cpp, CTest
    core-semantic-contract in all four runners): FakeCore satisfies the
    target contract outright and the RealCore create/remove rows are the
    standing RED GATE until W3 makes the role lifecycle live (import
    visible immediately without restart; remove loaded stopped role live).

09G execution status (2026-11-27): W1 DONE (evidence:
    docs/toad-steps/09g-execution-log.md). W1.1 moved authorization to the
    root-owned operator registry (/etc/kikimora/operators.d) with peer
    authorization against SO_PEERCRED (fail closed on malformed entries;
    the legacy server-GID path stays for CLI/admin). W1.2 added the
    pkexec helper kikimora-authorize-user (PKEXEC_UID only; registry
    write + systemctl enable --now + the per-uid ACL apply). W1.3
    packaged helper/policy/service hook (ExecStartPost --apply-runtime-
    acl, pkexec+acl in Depends, no usermod remediation; the fresh
    lifecycle row proves the in-session activation). W1.4 added the typed
    transport problem state (none/access-denied/server-missing/
    connection-refused/other; an Unavailable core is never called
    API-incompatible; coreIncompatibleBanner/coreUnavailableBanner/
    initializeKikimoraButton). W1.5 added the async pkexec initialization
    with an immediate reconnectNow on success and the GNOME desktop-file
    identity. W1.6 made Linux autostart purely per-user. The W1
    acceptance journey (the SAME test that pinned first_run_unusable in
    W0.2) now requires and PASSED the full same-session first-run on
    ubuntu2604: GNOME launches the packaged UI in the real Wayland
    session, the UI offers Initialize for the access-denied transport
    state, one polkit authorization activates the core and the SAME
    process reconnects (startup_ready, zero roles, no kikimora group),
    and the autostart off/on rows behave at the next login. The journey
    deb: df542aec... at source bf5e7ab with the v0.6.0 companion.

09G execution status (2026-11-28): W2 DONE (evidence:
    docs/toad-steps/09g-execution-log.md). W2.3 replaced every
    special-case completion with one request-scoped protocol: mutating
    invokables return a fresh request id, exactly one
    commandFinished(requestId, method, ok, message, fieldErrors) per id,
    the reply frame stays the success authority, the authoritative
    snapshot of the same frame applies BEFORE the completion, a disconnect
    fails every pending id, fixed ids stay reserved for protocol/read
    traffic, the subscription fingerprint covers every UI-bound role
    field, and the wire response carries field_errors for W3/W5. The same
    commit already carried the W2.4 removal of the optimistic profile
    switch and membership caches (the authoritative snapshot is the only
    writer) plus the RealCore-side id addressing follow-ups. W2.5 made the
    RoleDrawer canonical: liveRoleData re-resolved by stable id on every
    revision, the inline editable detail panel and the duplicate action
    path deleted (JRN-23), the sheet's role click opens the same drawer,
    profile/route drafts are explicit local state that a dirty snapshot
    never overwrites. W2.6-W2.8 gave every mutating surface
    operation-local pending/error (profile selector, default-route row,
    drawer IPv6/membership/routes saves, remove dialog closing only on
    success, create sheet, diagnostics capture, tunnel import — the
    global last-command strings are diagnostics-only now), one
    actionAllowed gate for every role action (secondary actions had none),
    and the composite dirty close with section-named discard. W2 gates:
    full required-suite matrix green at 33a8850 (real-core-client 35/0,
    ui-behavior 43/0, the rest green; core-semantic-contract 3/1 = the
    standing designed W3 red gate, unchanged).
    Next: W3 live role lifecycle (W3.1 role-state/secrets paths + full
    Config writer).

09G execution status (2026-11-28): W3 DONE (evidence:
    docs/toad-steps/09g-execution-log.md). The live role lifecycle landed as
    W3.1 explicit role-state/secret roots plus a full Config writer, W3.2/W3.3
    dynamic Controller and SelectedRouteManager role registration, W3.4/W3.5
    canonical import types with core-owned secret files, W3.6/W3.7 one live add
    transaction and the live remove transaction, W3.8-W3.10 the live CRUD API
    surface with capability-gated desktop import and no restart assumptions,
    plus the mandatory live lifecycle gate rows. A created or imported role is
    visible in the next authoritative snapshot without a core restart.

09G execution status (2026-11-28): W4 DONE (evidence:
    docs/toad-steps/09g-execution-log.md). W4.1 added the durable per-profile
    default preference and, in the residual audit, the startup reconciliation
    that was never actually CALLED. W4.2 carried that preference into the
    existing crash-atomic composition transaction and made CreateProfile commit
    the new profile's default inside it. W4.3 completed the wire surface the
    previous commit claimed but did not dispatch (SetProfileDefault), and made
    the protected handover profile-aware. W4.4 replaced the old
    "flip activeProfile, persist, settle" switch with one journaled operation
    (prepared -> bypass_in_progress -> bypass_committed -> desired_committed):
    the target default is staged as an unpublished warmup role, the target
    intent is persisted before the protected handover, the in-memory commit
    happens only after the handover succeeded, promotion publishes exactly once,
    and startup recovery finishes or rolls back the recorded outcome BEFORE any
    role/profile state is loaded. policyMu is released across the readiness wait
    because compositionTransition rejects every other policy mutation. W4.5-W4.7
    added profile rename, profile remove with the required fallback switch, and
    DisconnectDefaultRole with the advertised "disconnect-and-direct" action
    while DisconnectRole keeps its fail-closed rejection. W4.8 put all of it in
    the desktop: the default-route row edits the configured per-profile
    preference with an inline precondition instead of an impossible choice, the
    selector is a single one-action switch with live progress, the profile sheet
    renames/deletes behind profile-crud-v1, and both backends close their
    mutation gates from the core's own composition_transition.

09G execution status (2026-11-28): W5 DONE (evidence:
    docs/toad-steps/09g-execution-log.md). W5.1/W5.2 separated the immutable
    technical role id from an editable display name and added the non-secret
    configured projection to the snapshot and the fingerprint. W5.3 gave the
    desktop the same separation (a stopped role still shows its configured
    server/interface/address/MTU). W5.4/W5.5 defined the explicit role patch and
    a pure builder that validates on a deep clone, so a rejected edit cannot
    touch the live configuration. W5.6 added a forced config-reload recovery
    action distinct from a transport restart, with every driver implementation
    updated in the same commit. W5.7/W5.8 made UpdateRole transactional: a
    stopped role commits durably, a connected role proves the new configuration
    on a replacement process and otherwise restores the exact old bytes, and an
    unproved rollback quarantines policy authority instead of reporting a
    half-applied edit. W5.9 made the role configuration editable in the drawer
    with a write-only credential and a draft that joins the composite dirty
    close. Gates: Go unit/race scopes green; Layer A/B required suites green
    (real-core-client 36/0, role-list-model 13/0, system-theme 5/0, ui-behavior
    44/0 over five consecutive runs, ui-accessibility 10/0 +DPR2, tray-menu
    12/0). The Layer-C real-core suites need the lab VM and a real Leshy; that
    run is NOT yet recorded.
    Current: W6.3 release closure remains PARTIAL. The operator accepts testing
    on the VM's Qt 6.10.2 with the project pin left at Qt 6.8.3. On 2026-12-03,
    nine linux-6.10.2 golden images were added; the fresh desktop build, required
    suites, and full CTest matrix passed, including ui-visual-state. The visual
    comparison subgate is GREEN under the accepted SDK-version risk. W6.3 still
    needs an exact candidate source head/artifact; W6.4 remains downstream of
    that candidate. See the latest W6 evidence in
    docs/toad-steps/09g-execution-log.md.

Historical continuation snapshot (2026-12-06 13:00 UTC; superseded by the
2026-12-08 status below; full records are in
`docs/toad-steps/08d1-execution-log.md`):

~~~text
Installed package: `1.4.0+diag.20261206.8`, diagnostic-only, not a release
candidate. It includes the Core startup barrier and pinned Leshy
`b87fea8d0145f9c5261b9854f8af2ac659fc0695`. Tracked diagnostic1 exercised the
barrier but failed G6 while selected routes remained parked; G7 was not reached.

Latest read-only live check on `.51` at 13:00 UTC: Core and Leshy active,
`Restart=on-failure`, `NRestarts=0`, and root disk has 639 MiB free (96%). The
barrier is installed and the last diagnostic cleanup left no Core drop-ins.

Source tracing found that ordinary replacement startup validated Toad and then
called `ObserveRestoration` without `RestoreSelected`. The dirty host source now
restores selected routes before that proof, bound to the validated process,
Toad generation, operation and underlay while `validationInFlight` excludes a
competing recovery reservation. The focused regression and full
`go test ./internal/control -count=1` pass on the host. This fix has not yet been
built or installed on `.51`.

The full VM `go test ./...` passed on 2026-12-03 against that run's existing
dirty source tree; it was not run against today's startup-restore fix. The full
VM Qt 6.10.2 CTest matrix also passed 12/12 with the project pin left at 6.8.3.
These are completed test lanes, separate from the still-open tracked G6/G7 and
exact candidate acceptance.

Across the `.5` and `.6` diagnostic runs, the configured VPN profile SHA-256
remained
`1132d51a6cbcd1d7045636a53504c2a8a728a8c6776f76cb0cb12444c8dbf0de` and
`bypass.conf` remained
`797e1d8cb4dd887cd57ab7faa92b8fe4008975229bc4b638b187383f42674f77`.
Installation completed, but the first post-install recovery is not accepted:
at 08:26 UTC Core is Ready while aggregate/`fra-amnwg` remain Recovering,
awaiting an AWG2 handshake. `kk-fra-amnwg` is UP at ifindex 93, but both
selected `/32` routes are fail-closed as unreachable; the default route remains
direct via LAN. Leshy is stuck in `start-pre`; its 45-second startup gate has
timed out repeatedly (`NRestarts=7`) and the DNS integration unit is inactive.
`ip route get 1.1.1.1` selects the LAN gateway, so a generic HTTPS 200 is not
tunnel-egress evidence. Disk has 1.6 GiB free (89% used).

Immediately before `.5`, diagnostic `.4` had one successful first-attempt
StopRequest replay, but tracked issue #31 attempt 1 failed G4 after five Leshy
starts hit systemd's start limit; attempt 2 had captured G6 state with the old
checkpoint ifindex 91 and recreated TUN ifindex 92. A 07:48 live read showed
eventual recovery and tunnel egress only after retries (`NRestarts=5`). These
are historical `.4` results, not evidence that `.5` passes G6.

At 08:26 UTC the post-install AWG2 handshake and Leshy gate were still pending;
the routes remained fail-closed. Do not infer success from Core Ready, a generic
LAN HTTPS response, or an interface being UP. The canonical helper's `discover
ubuntu --source` still returns fallback `.74`; continue using explicit
`--host 192.168.1.51` for the existing VM.

Read-only recheck at 08:36–08:40 UTC: `.5` recovered automatically after nine
Leshy restarts. Core and aggregate are Ready; startup and route authority are
open; `fra-amnwg` validation is healthy, connected, and published at generation
7. The AWG session reports a fresh handshake and nonzero RX/TX. The endpoint
`72.56.119.116:31912` resolves to itself and its lookup uses `enp0s3` via the LAN
gateway; both selected test `/32`s use `kk-fra-amnwg` from `10.8.1.4`. A direct
`curl --resolve` with proxy use disabled to the G7 endpoint returned HTTP 200
from local `10.8.1.4`.
The role checkpoint is schema 2, route generation 7/mode generation 1; both
entries are Active with `Desired == Owned` on ifindex 93, and no park remains.
`profile-switch.json` is absent, so the schema-6 rebind is durably complete on
this run after retries. This proves current tunnel egress and eventual rebind,
not first-attempt G6. Leshy is active with `NRestarts=9`; the initial nine 45s
gate timeouts recorded only the generic timeout, not the exact denied-permit
reason. There is still no evidence of a Leshy/handshake dependency cycle. The
recovery counter is 1675; code increments it per `RunRecoverySteps` invocation,
so the high count remains unexplained. The tracked single-role G3–G7 run on
diagnostic `.5` completed at 08:50 UTC: G0/preflight, G1, G3, G3b, G4 and G5
PASS; G2 SKIP for no second real role; G6 FAIL after its standard 180-second
deadline; G7 was not reached and G8 is unavailable without a second VPN client.
The failure timeline showed the role awaiting an AWG2 handshake with route
authority closed and selected routes parked; three 45-second Leshy startup-gate
timeouts preceded the harness deadline. The journal contains only the generic
timeout, not the exact permit-denial reason. Harness SHA-256
`69102040fb04dd7e71cf399b0df4f994093b566b1641443de1169164670b3270`; output is
`/var/tmp/kikimora-r8b-vm-disconnect-diag5-20261206`.

Harness cleanup completed: at 08:54 UTC Core/aggregate/role and Leshy were
Ready/active, the DNS owner unit was active/exited, the restart marker was absent,
and the profile and `bypass.conf` hashes matched their pre-run values. Route
lookup for `8.47.69.0` again used `kk-fra-amnwg`; disk remained at 1.6 GiB free
(89%). This eventual cleanup/recovery does not turn G6 green. The separate
direct tunnel-egress proof above remains valid but does not satisfy marker-restart
acceptance. G6 failure is confirmed; a Leshy/handshake dependency cycle remains
unproven.

Diagnostic `.6` trace on 2026-12-06: the tracked G3–G7 rerun again reached the
G6 marker restart but did not prove recovery within its 180-second window. At
09:29:11 the Core snapshot had `startup_ready=true`, `route_authority_ready=false`
in managed mode and the Leshy gate returned `permit-absent`. The role first
reported selected routes still parked, then awaited an AWG2 handshake while
route authority stayed closed. Leshy `ExecStartPre` timed out after 45 seconds
three times. The vm.py Paramiko stdout reader timed out before returning the
harness exit status, so do not mark this run PASS. The safe trace is retained at
`/var/tmp/kikimora-r8b-vm-disconnect-diag6-20261206/selected-route-debug.log`.
Tracked harness SHA-256 remains
`69102040fb04dd7e71cf399b0df4f994093b566b1641443de1169164670b3270`.

The debug-capture cleanup removed its systemd drop-in, reloaded systemd and
restarted Core; the post-cleanup Ready check passed. The current `.6` read shows
Core, Leshy and DNS owner active, Core `NRestarts=0`, restart markers absent,
profile SHA-256 `1132d51a6cbcd1d7045636a53504c2a8a728a8c6776f76cb0cb12444c8dbf0de`
and `/etc/kikimora/leshy/bypass.conf` SHA-256
`797e1d8cb4dd887cd57ab7faa92b8fe4008975229bc4b638b187383f42674f77`, matching
their protected baseline. Root disk has 1.1 GiB free (93%). The first denied
decision is now known (`permit-absent`); the reason route authority never
finishes is still open.
~~~

Current continuation status (2026-12-08 15:15 UTC; existing Ubuntu VM `.51`):

- The canonical helper verified `ubuntu2604` at `192.168.1.51` (`enp0s3`). Core,
  Leshy and `kikimora-leshy-dns.service` are active. Core is Ready, aggregate is
  Recovering, and `fra-amnwg` is awaiting an AWG2 handshake. Root disk has
  616 MiB free (96%). The helper's discovery still returns fallback `.74`; use
  explicit `--host 192.168.1.51`.
- The focused AT-SPI autostart driver contract passed on the Ubuntu VM. This
  covers accessible on/off actions only; the 26-step installed journey has not
  run and the driver still lacks its profile/role lifecycle steps.
- GitHub's latest published release remains 1.4.0. The available Linux Actions
  artifact is from run `48009957546`, source `72f0c814567d41c4ff1e53d12cc50032ac265450`;
  that Build packages run failed its Windows MSI/zip job. It is not the current
  dirty source and is not an exact 1.5.0 candidate.
- The latest pushed source head `6c4c5c3bb2acdd070f9b009a2a8cc56862c2c5b3`
  has failing Toad core and ShellCheck workflows: the service-cutover contract,
  Windows Go unit tests, and `SC2329` in the installed-journey harness. These
  results belong to the pushed clean head, not the uncommitted local worktree.
- W6.6/W6.7 remain gated on a clean, identified 1.5.0 candidate. Real-provider
  OpenConnect G2 awaits the operator password; AmneziaWG G6/G7 still lack the
  live handshake and tunnel-bound DNS/HTTPS proof. No VPN configuration was
  changed during this check.
- At 15:15 UTC the live package still reads `1.4.0+diag.20261207.12`; `kk status`
  reports Core Ready, aggregate Recovering, and `fra-amnwg` awaiting an AWG2
  handshake. The root filesystem has 627 MiB free (96%). The unit run below
  operated only on the source snapshot and did not install a package or alter
  VPN/service state.
- R8B process-exit recovery now replays underlay changes under the same managed
  reservation: an unusable epoch keeps the restart authority parked, the next
  usable epoch advances one attempt revision, and endpoint proof precedes
  transport start. An explicit Disconnect revokes deferred restart authority;
  `recoveryPendingEpoch` clears only after selected-route and publication proof.
  Three focused control tests and the complete `internal/control` and
  `internal/core` unit packages passed on `.51`. The VM test tree was an existing
  dirty snapshot with only these two files refreshed (SHA-256 values recorded in
  `09g-execution-log.md`), so this is not a full-tree source archive or a clean
  release identity. A full-source exact-head matrix rerun remains open.
- The execution cursor remains **R8A**, as set by the current audit packet. The
  process-exit results above are supporting source evidence; they do not close
  the R8A residual blockers or advance the cursor to R8B.

Source continuation (2026-12-08 15:34 UTC; existing Ubuntu VM `.51`):

- The public `Handle("CreateTunnel")` path uses `CreateTunnelLive`. In managed
  mode it writes a staged TOML and a lifecycle record with role, zone, activation,
  generation and config hash; it does not enroll the role in the current core.
  The legacy Go `Manager.CreateTunnel` entry point now delegates to the same
  transaction, closing its disk-only staging bypass in the local worktree.
- Added `TestHandleCreateTunnelStagesManagedRoleAddition`, which exercises the
  API response and verifies the staged identity/hash, absent active TOML and
  absent live enrollment. It also checks the legacy Go entry point. The focused
  create/staging tests passed, followed by `go test -p=1 ./internal/control
  -count=1` on `.51` (56.163s).
- The VM tree at
  `/var/tmp/kikimora-r8b-recovery-trace-20261208` was an existing dirty source
  snapshot. Only `config_api.go`, `role_create_live.go`, and `config_api_test.go`
  were refreshed; local/VM SHA-256 values match, recorded in
  `09g-execution-log.md`. This is supporting overlay evidence, not a complete
  current-tree archive or release identity. Tests did not install a package or
  alter VPN, service, or system configuration.
- R8A remains the cursor. The profile-journal crash matrix, complete managed
  add/retirement replay and cleanup matrix, and desired/default route consistency
  plus strict generator gates remain open. No stage or Ubuntu production-ready
  claim is made.

Source continuation (2026-12-08 15:47 UTC; existing Ubuntu VM `.51`):

- A focused 16-file archive overlay was applied to the same VM test tree; archive
  SHA-256 `f1db4ee99de3755b5084b9068bdf5339ad7f48d257c88b6b147f2d80cbb1791a`
  matched on host and VM. The overlay contains the current routing-list renderer,
  strict generator, selected-route identity, desired-policy source and related
  tests. Together with the earlier three-file overlay, the tested tree remains
  partial and does not identify a complete current checkout.
- Focused stable-zone, unknown-list, duplicate-zone, zoneless default-owner and
  strict-generator checks passed. Full `go test -p=1 ./internal/config
  ./cmd/kikimora-core ./internal/control -count=1` also passed on `.51`.
- The old §6.3 implementation defects are now corrected in the dirty worktree:
  no disk-only `SetRoutingList`, role lists render through validated `RoleZones`,
  managed default owners require a loaded unique zone, and standalone generation
  fails closed on malformed bypass policy. These unit results do not prove the
  runtime custom-zone route path or the full crash/restart matrix.
- R8A remains the cursor. Profile-journal crash acceptance, full managed-add and
  retirement replay/cleanup, desired/default consistency across startup and
  runtime, custom-zone route proof, and exact-current-tree acceptance remain.
  Production readiness is not established.

Source continuation (2026-12-08 18:25 UTC; existing Ubuntu VM `.51`):

- Refreshed the existing VM test tree with the current source overlay archive
  `src-v16.tar.gz` (SHA-256
  `7a4c6c649295db3d234141ee38cdb8eda6b716c08da9c93b111f8ae9ef919fd5`). The
  overlay is not a clean, complete checkout identity. Focused process-exit
  Quiesce and replacement-gate tests passed on the VM.
- The full managed-Leshy harness v16 passed rows 1–11 and failed row 12 before
  replacement launch. The recovery status reports
  `prepare endpoint policy for Toad "primary": managed replacement recovery
  proof is stale: replacement launch is already authorized`. Rows 12–13 and the
  remaining full-suite acceptance stay open.
- Asa's review traced the failure to the call chain:
  `StartTransport` grants the one-shot replacement permission, then
  `restartRole` reaches `startRoleProcess → prepareRoleStart`, which calls
  `ApplyEndpoint` again. The proof validator correctly refuses to accept a
  Quiesce proof after the permission is set. The failing path does not reach
  `BeginToadGeneration`; whether the repeated native endpoint reconciliation
  changed the kernel before rejection was not established.
- The reviewed direction is to issue the permission after the last potentially
  writing preparation, immediately before `BeginToadGeneration`, bound to the
  same reservation/attempt and endpoint epoch. Do not weaken Quiesce proof
  validation; a stale epoch must keep parks and selected-route admission closed.
  This next source change has not been made.
- Post-run VM cleanup was verified: `kikimora-core`, `leshy`, and
  `kikimora-leshy-dns` are active, the default route is back through
  `192.168.1.1 dev enp0s3`, and no test network namespace remains.
- The cursor remains **R8A**. This harness failure and review do not close the
  profile-journal, tunnel-lifecycle, or desired/default-route consistency gates;
  Ubuntu production readiness is not established.

Source continuation and Asa review (2026-12-08 19:07 UTC; existing Ubuntu VM
`.51`):

- The v17 change moved replacement authorization past endpoint preparation. The
  focused managed-process-exit regressions and full `internal/control` plus
  `internal/core` Go package runs passed on the Ubuntu VM. The full tracked
  managed-Leshy harness again passed rows 1, 1b and 2–11. Row 12 now gets past
  the prior pre-launch failure and starts the replacement, but fails while
  waiting at `unfreeze-selected`; diagnostics report
  `selected-route freeze ownership changed before admission reopened`. Rows
  12–13 remain open.
- Asa's independent review found that the error identifies a failed final
  admission transition, not which predicate failed. `UnfreezeSelected` calls
  `Unfreeze`, which is intentionally a no-op while the recovery reservation
  owns the freeze; `finalizeManagedRecovery` then checks recovery generation and
  `finalizeRecovery` ownership/proof fences. Do not weaken these checks from the
  generic error alone. The next step is a single tagged-build trace from
  `transferRecoveryFreeze` through restore/observe/unfreeze and finalization,
  recording reservation token/revision, frozen state, route/publication
  generations, and the first rejected predicate.
- Host and VM hashes match for the changed replacement/control files, selected
  route/finalization files, recovery barrier, focused regression test, and tracked
  harness. The VM tree is still a partial overlay and the harness source SHA is
  `unknown`; this does not establish a complete current-tree or release-candidate
  identity. Earlier PASS results remain valid for the tested v17 build only.
- Post-run services are active, the LAN default route is unchanged, and no test
  network namespace remains. The root filesystem is 97% used with 555 MiB free.
  No package, VPN profile, service configuration, or system configuration was
  changed.
- R8A remains the cursor. The profile-journal, tunnel-lifecycle, desired/default
  consistency, and exact-current-tree acceptance gates remain open. Ubuntu
  production readiness is not established.

Previous continuation and Asa review (2026-12-08 19:30 UTC; Ubuntu VM `.51`):

- The opt-in v18 recovery trace was added to the existing partial VM overlay.
  `go test -p=1 ./internal/control ./internal/core -count=1` passed there. The
  tracked full managed-Leshy harness passed rows 1, 1b and 2–11; row 12 still
  fails because the replacement continuation does not reach the
  `unfreeze-selected` barrier. Rows 12–13 remain open.
- The trace identifies the finalization rejection: all selected-route predicates
  passed, but `commitReady` rejected `role-not-recovering` because Core already
  reported `Ready`. CodeGraph traced this to healthy `Controller.CompleteValidation`
  promoting the role unconditionally through `Manager.ValidateRole`; the
  deferred-ready Engine path suppresses only its own later Ready commit.
- Asa's review confirms this is separate from the missing barrier. After
  `ErrToadRestartPending`, the continuation performs validation, selected-route
  restore/observation, publication and Leshy resync manually, then finalizes;
  it never dispatches the final `RecoveryUnfreezeSelected` step. A successful
  manual finalizer therefore still cannot produce the expected step barrier.
- Keep ordinary validation promotion unchanged outside the exact replacement
  reservation. Under that reservation, healthy validation must retain its proof
  while the role remains `Recovering`; the same owner then runs
  `RestoreSelected → ObserveRestore → Publish → ResyncLeshy → UnfreezeSelected`.
  The last step performs exactly one atomic Ready/generation/admission commit,
  and its barrier follows success. Any failure leaves the role Recovering and
  frozen with no barrier. Preserve the existing process-exit proof, one-shot
  replacement permission, reservation and epoch fences; do not accept a
  premature Ready or weaken finalization checks.
- The replacement continuation is implemented in the dirty working tree but is
  not closed: the current overlay passes row 12, while row 13 fails its exact
  ownership proof. R8A remains current; Ubuntu production readiness is not
  established.

Latest continuation and Asa review (2026-12-08 20:10 UTC; Ubuntu VM `.51`):

- The working tree now contains the managed replacement continuation under its
  exact deferred-validation reservation. Healthy validation retains proof while
  the role stays Recovering; the final UnfreezeSelected step performs the single
  generation/Ready/admission commit. That same atomic product commit clears the
  completed recovery step and error.
- On the VM, gofmt -d, bash -n, and go test -p=1 ./internal/control
  ./internal/core -count=1 passed; ordinary and tagged Core binaries built in
  /dev/shm. The current full harness passed rows 1–11 and row 12, including
  Ready plus empty recovery.step at the unfreeze barrier.
- Row 13 did not reach its park barrier. The second Toad replacement was refused
  because selected route 2001:db8:dead::10/128 had no exact ownership proof for
  the exiting generation. The interface-replacement step was not reached.
- Asa reviewed the current result: row 12 matches the agreed contract; row 13
  is a separate ownership/proof blocker, and no causal link to recovery-status
  cleanup is established. Next, compare row-12 commit, BeginToadGeneration,
  row-13 pre-kill state, and Process.Wait for the same IPv6 identity, including
  PID/generations, publication and route generations, registry/checkpoint
  Desired/Owned, ifindex, and kernel row.
- The current harness SHA is
  c3e9bcafebbbd4e8e776df3b635f588bd6074ead7372963a5c505294c76f423d and its
  source SHA is unknown because the VM uses a partial overlay. Earlier results
  from a different harness revision are not combined with this run. R8A remains
  the cursor; row 13, remaining audit gates, exact-current-tree acceptance, and
  Ubuntu production readiness remain open.

Asa follow-up review and stop point (2026-12-08 20:26 UTC):

- Same-run checkpoint root and route records have `route_generation=1`; the IPv6
  record is active with `ToadGeneration=1796760494392176426`, Desired/Owned
  ifindex 3. Finalization trace reports identity/current route generation 1 and
  publication generation 1, with generation 2 requested. Route-generation drift
  is the leading explanation, not a proven cause: the exit guard reads the live
  registry, and its row-13 pre-kill values and exact failed comparison were not
  captured. Row 12 still passes in this same run.
- Before any source change, capture the same IPv6 route immediately after row-12
  `unfreeze-selected` and before the row-13 kill: manager route generation, live
  registry generation/state, checkpoint, PID/ToadGeneration, Owned.ifindex, and
  exact kernel route. Record expected/actual values for all three exit-guard
  ownership comparisons; a broad harness rerun is unnecessary for this proof.
- Preserve row 12's passing contract (one generation increment, Ready and
  admission opening only after proof, barrier after commit) and the exact
  fail-closed row-13 ownership guard. No source change is made pending the trace.
  R8A remains current; row 13 and Ubuntu production readiness remain open.

Asa review and stop point (2026-12-08 21:14 UTC; Ubuntu VM `.51`):

- The recovery-generation change was exercised on the Ubuntu partial overlay.
  The focused `internal/control` tests passed, including the injected failure
  before checkpoint write, a post-write failure/retry at the same N+1, the
  failed Ready callback rollback, and the existing Process.Wait fence test.
- In the tracked managed-Leshy run, rows 1–15 passed. At both the row-12
  `unfreeze-selected` boundary and row-13 pre-kill boundary, manager generation,
  both Active registry entries, and durable checkpoint root/entries were all
  generation 2. Product and route ToadGeneration matched; Desired equaled Owned
  at ifindex 3, and the exact IPv6 kernel row was present. Row 13 then passed the
  replacement from ifindex 3 to 4 and restored ownership.
- The overlay harness SHA was
  `91b67ae73a822109f883bb63a75e670fef9f09321796f3eeb4835677873e3605`; source
  SHA remains unknown because this VM run used a partial overlay. Do not merge
  these results with a different source identity or treat them as exact-current-
  tree acceptance.
- Row 16 did not run: row 15 sets `CORE_PID=""` after killing the Core, and row
  16 immediately repeats `kill -9 "$CORE_PID"`. The harness exits before starting
  the replacement Core. Asa reviewed the boundary and recommends fixing only
  this row-15/16 control flow, then proving that the new Core reconstructs the
  saved crash checkpoint and ownership.
- Asa also identified an empty-inventory edge case in
  `persistRecoveryCheckpoint`: copying zero entries with `append` to a nil slice
  leaves `Entries == nil`, which the checkpoint validator rejects. The targeted
  unit test seeds one Active entry. Production recovery proof currently rejects
  an empty registry, so this is not an observed live regression; explicitly
  cover the helper's empty-checkpoint representation while retaining the
  production non-empty proof requirement.
- After the harness cleanup, both installed VM units remained active. Disk had
  521 MiB free on `/` and 1.1 GiB free in `/dev/shm`; no package was installed.
  Asa confirms this is the correct stop point: keep R8A current, close the two
  narrow checks above, then continue the remaining audit gates. Ubuntu
  production readiness and exact-current-tree acceptance remain open.

### Asa follow-up review and stop point — 2026-12-08 21:25 UTC (Ubuntu `.51`)

- The two narrow follow-ups are closed on the tested partial VM overlay. The
  checkpoint helper now preserves an empty inventory as `Entries: []`; the new
  schema-2 generation-8 write/read unit test passed. The existing production
  proof requirement for a non-empty registry is unchanged.
- Harness row 16 now starts a fresh tagged Core from row 15's crash checkpoint
  without issuing a second kill. It verifies two registered and active records
  in the new Core and the exact IPv4/IPv6 kernel routes, without a DNS query.
  The focused `internal/control` tests passed, including this empty-checkpoint
  case and the generation-finalization/admission-fence regressions.
- The tracked managed-Leshy harness passed rows 1–18. This retains row 12's
  unfreeze barrier, row 13's exact-ownership guard and ifindex 3→4 rebind, row
  15's fail-closed crash behavior, and completes row 16 recovery plus rows 17–18
  Forget/Flush and DisconnectAll. Final result: `MANAGED-LESHY ROUTING SUCCESS
  (full suite): PASS`.
- Asa reviewed the exact changes and this evidence; no regression was found in
  the reviewed scope. This is a closure of those two checks on this overlay,
  not a production-readiness decision.
- Provenance: harness SHA
  `403712436871c266ffa1c651606fd2bed46ef93b007bb7bffa6e62703179854e`; tagged
  Core SHA `78ee4822f339c0e782993c99074c92e4c29bcbf538d47b5e4bf0120fb400a42a`;
  source SHA unknown because the VM used a partial overlay. Do not count this as
  exact-current-tree acceptance. After cleanup, Core and Leshy units were active
  and no test network namespaces remained.
- Stop here for review. R8A remains the roadmap cursor; bind the overlay evidence
  to an exact full source snapshot, rerun the required gates on that identity,
  then continue R8A residuals and R8B → R8C → P1R2 → X1R2 → native C8R.
  Ubuntu production readiness remains open.

### Latest managed-retirement startup-proof continuation and Asa review — 2026-12-09 01:34 UTC (Ubuntu `.51`)

- Early startup replay now performs retirement cleanup without restarting Leshy
  and retains each `resources_clean` tombstone and original `OperationID`. After
  desired-state restore and the other startup recovery work, the finalizer runs
  immediately before `MarkStartupReady`; it proves the final source and
  desired/default policy, then clears the tombstone only after the applied Leshy
  policy is verified.
- The permit is bound to the exact already queued `leshy.service` `start` job by
  ID and type, whether systemd reports that job as `waiting` or `running`. The
  Core startup barrier rechecks that identity around permit validation without
  consuming it. The authenticated `ExecStartPre` peer consumes the permit for
  that job; Core then verifies the active invocation, process and config identity
  before clearing the durable retirement record.
- The Ubuntu test observer begins with the exact queued job in `waiting`
  (`active=false`), exercises the Core barrier on that same job, then transitions
  it to `running` and consumes the permit once. The crash/replay matrix covers all
  nine retirement cutpoints through `before_tombstone_clear`. Job, invocation,
  operation-ID and config-digest substitutions fail closed and retain the same
  `resources_clean` tombstone and ID.
- On Ubuntu VM `.51`, both the focused retirement matrix and full packages passed:

  ~~~bash
  go test -p=1 -count=1 \
    -run '^(TestManagedRoleRetirementCrashRestartMatrix|TestProveManagedRoleResourcesCleanRejectsLiveResources|TestProveManagedRoleResourcesCleanRemovesEmptyCheckpoint|TestFinishManagedRoleRetirementRetainsTombstoneUntilFinalProof)$' \
    ./internal/control
  go test -p=1 -count=1 ./internal/control ./cmd/kikimora-core
  ~~~

  The full packages passed (`internal/control` 53.396s,
  `cmd/kikimora-core` 2.949s). The complete `toad` Go module archive matched on
  host and VM at SHA-256
  `4e4883fb185cf01b37a3bc82a3b16ca4719d0199e72a82977f954a459015190a`. This is a
  complete module snapshot from the dirty worktree, not a clean release commit or
  whole-repository source identity.
- Asa's first review found that the earlier observer incorrectly reported the
  queued job as already active; real systemd reports it as waiting behind Core.
  The finalizer now accepts the exact job ID/type while waiting, and active
  receipt reuse requires that no job ID exists. Asa's follow-up confirms this
  closes the reviewed blocker and found no other blocker in the scoped code.
  Review scope was the retirement startup proof and tests, not the dirty tree.
- This remains source-test evidence with an injected observer. Installed-systemd
  acceptance is open: on the candidate package, prove that the same queued job
  passes its first `ExecStartPre`, Leshy applies the final generated policy, and
  the tombstone clears only after both source-policy and desired/default proofs.
  The VM still has package `1.4.0+diag.20261207.12`; Core and Leshy are active, and
  no package, VPN profile, service or system config was changed by these tests.
  R8A remains current; remaining audit gates, exact-candidate acceptance and
  Ubuntu production readiness remain open.

### Qt UI build and SSH interruption; Asa stop-point review — 2026-12-09 02:10 UTC (Ubuntu `.51`)

- A deterministic source archive from the dirty worktree matched on host and VM
  at SHA-256
  `ce863c8faf96accd60f80a8e3f968467f5c366e19d0b9e7c6b2e5fff0e0e4eec`. On the
  VM, CMake configured and `cmake --build /tmp/kikimora-ui-build --target
  kikimora-ui --parallel 1` passed with Qt 6.10.2. This was an application build
  only; no Qt CTest suite ran. The earlier `ui-visual-state`/aggregate-state
  failures are therefore not closed by this result. The production Qt pin stays
  6.8.3; the available 6.10.2 SDK is accepted for this test run.
- An integrated diagnostic package build was launched on the VM from that
  archive, with base Git SHA `bfcee05e5b751a6af5ffcf7b768cabaf05cee551`, the
  archive SHA above, and pinned Leshy SHA
  `b87fea8d0145f9c5261b9854f8af2ac659fc0695`. `vm.py` timed out while reading SSH
  output. Whether the process completed and whether a usable package exists are
  unknown; do not rerun before inspecting the VM and its output directory.
- The canonical helper still discovers `.51`; ping and TCP/22 connect, but SSH
  does not send a protocol banner and `vm.py run ubuntu "hostname"` fails. The
  last successful remote read showed installed package
  `1.4.0+diag.20261207.12`, Core and Leshy active, `graphical.target` active,
  `/etc/kikimora` 52 KiB and `/var/lib/kikimora` 12 KiB. No package install,
  purge, VPN-profile edit, or service/system configuration change was made.
- Asa's review recommends pausing VM mutations until SSH returns. First inspect
  service state, free space, build process/logs and any artifact; validate an
  existing artifact before considering a rebuild. The next installed-systemd
  gate is a first-attempt retirement replay with no timeout/retry, followed by
  exact release-candidate acceptance. R8A remains current; installed-systemd,
  Qt CTest, exact-candidate and Ubuntu production-readiness gates remain open.

### Diagnostic candidate recovered, protected backup, and ordinary upgrade — 2026-12-09 (Ubuntu `.51`)

- After the first integrated build timed out, inspection found no running build
  process or package. Under Asa's memory/headroom guidance, only the reproducible
  `/tmp/kikimora-go-build` cache and obsolete
  `/tmp/kikimora-diagnostic-candidate-dist` artifact were removed; sources, logs,
  VPN data, and service state were retained. The bounded retry then completed.
- The VM's `/var/tmp/kikimora-integrated-diagnostic-20261209/dist/SHA256SUMS`
  verifies both artifacts: `.deb`
  `65f8d380244dfd966a820b0de19096c90554084e5b70599b71d768320da5e753` and tar
  `2f516f8e3bf08a897428f2c557c71c14ee7f8721cd7f4fea941518b033150bbc`. Build info
  binds them to dirty source archive
  `ce863c8faf96accd60f80a8e3f968467f5c366e19d0b9e7c6b2e5fff0e0e4eec`, base Git
  SHA `bfcee05e5b751a6af5ffcf7b768cabaf05cee551`, and pinned Leshy SHA
  `b87fea8d0145f9c5261b9854f8af2ac659fc0695`. This is diagnostic evidence, not
  an exact release candidate.
- Before installation, a root-only (`0700` directory, `0600` files) recovery set
  was written under `/var/backups/kikimora-pre-upgrade-20261209/`: a tar of
  `/etc/kikimora` and `/var/lib/kikimora`, the route/DNS/service baseline, and a
  `dpkg-repack` recovery package for the previously installed
  `1.4.0+diag.20261207.12`. The VPN archive includes the real profile data and is
  not part of this repository. The archive excludes the live control socket.
- The ordinary upgrade to `1.4.0+diag.20261209.1` completed on `.51`; no purge or
  profile/config edit was performed. Core and Leshy are active. A protected
  before/after comparison found the default route, policy rules, DNS, profile
  default, and role state unchanged; the recreated `kk-fra-amnwg` interface got a
  new ifindex. Core is Ready, while `fra-amnwg` remains Recovering awaiting its
  AWG2 handshake and the aggregate remains Recovering. DNS remains on the
  underlay resolver, so this is not production-ready evidence.
- Asa's bounded review says the next gate may create a synthetic managed role,
  make its Leshy restart fail only if systemd rejects the request before stopping
  the current Leshy invocation, and verify the real `resources_clean` tombstone
  and unchanged invocation. Then use temporary `Restart=no` policies for one
  controlled Core startup, prove the exact queued Leshy job passes its first
  `ExecStartPre` and the final policy/tombstone proofs, and restore the policies.
  Stop on any mismatch; do not edit the tombstone manually or repeat a failed
  attempt. Purge is not part of this gate.
- The Qt production pin remains 6.8.3; 6.10.2 was used only for the accepted
  diagnostic build. No Qt CTest suite ran, so the prior `ui-visual-state` /
  aggregate-state failures remain open. R8A remains current; installed-systemd
  acceptance, remaining R8A rows, exact-candidate acceptance and Ubuntu
  production readiness remain open.

### Installed-systemd harness hardening and live DNS blocker — 2026-12-09 03:21 UTC (existing Ubuntu `.51`)

- The canonical helper's discovery still reports documented fallback `.74`; the
  explicit `--host 192.168.1.51` path reaches `ubuntu2604`. The installed package
  is `1.4.0+diag.20261209.1`; Core, Leshy and `kikimora-leshy-dns.service` are
  active. `kk dns status` says system DNS and Leshy auto-recovery are disabled,
  Leshy and `systemd-resolved` are active, and no Leshy DNS interface is active.
- A read-only live check found Leshy's UDP listener on `127.0.0.1:15353`, no
  listener on `15354`, and a timeout for
  `dig @127.0.0.1 -p 15353 example.com A`. The current generated configuration's
  `default_upstream` is `127.0.0.1:15354`; the repository documents that port as
  a DNS test-stub endpoint. The origin of this persisted setting is unverified.
  No DNS mode, upstream, profile, package or service was changed. This blocks
  live DNS acceptance independently of the managed-retirement systemd proof.
- Hardened the tracked
  `linux/tests/toad/managed-role-retirement-installed-vm.py` after Asa's prior
  review: it marks `RemoveTunnel` attempted before the API call and never retries
  an ambiguous removal; checks pending Core/Leshy unit jobs before removing
  temporary `Restart=no`; preserves the temporal `waiting` → `running` states for
  the same Leshy job ID; and requires a coherent snapshot bracketed by stable
  Core/Leshy invocation IDs with both startup and route authority ready and the
  tombstone cleared. It hashes the real AWG role config and protected secrets tree
  without recording their contents, and probes the live Leshy listener before and
  after controlled startup.
- The harness syntax check passed with `python3 -m py_compile` on VM `.51`. The
  acceptance scenario itself was **not run**: its baseline live DNS preflight is
  known to fail, so it would stop before creating the synthetic role or changing
  systemd. The VM copy used only for syntax checking lives under `/tmp`; it is not
  release evidence.
- Stop for Asa's review of the corrected harness and DNS gate. R8A remains the
  cursor. The installed-systemd test, live Leshy DNS, AWG handshake and
  tunnel-bound DNS/HTTPS, remaining R8A rows, exact-candidate acceptance, purge /
  cleanup acceptance, Qt CTest, and Ubuntu production readiness remain open.

### Asa review of the harness stop point — 2026-12-09

- Asa confirms the previous safety corrections: ambiguous `RemoveTunnel` is not
  retried; pending or uninspectable Core/Leshy jobs preserve `Restart=no`; the
  test records ordered `waiting` → `running` for one Leshy job and requires stable
  service invocations around startup/route-authority proof and tombstone clear.
  Hashing the AWG config and secrets tree does not expose bytes; symlinks are
  hashed as links, without following them.
- The two result-integrity defects Asa found have been corrected in the tracked
  harness: a timed-out `systemctl start` now fails the first-attempt gate even if
  its jobs later disappear; after DNS succeeds, the script rechecks that no
  Core/Leshy jobs remain and obtains a coherent snapshot with unchanged
  invocation IDs before restoring restart policy. Evidence now records the
  original `OperationID` and phase separately from the latest tombstone
  observation. The updated exact file passed VM-side `py_compile`; this is not
  stateful acceptance.
- Historical stop-point note: the DNS timeout and saved archive did not identify
  the earlier writer of `127.0.0.1:15354`. The user later directed the work away
  from origin tracing and Asa resolved the fixture-based test boundary in the
  newer section below. The earlier statement that no stateful retirement test
  had run was accurate at this stop point; the later single attempt is recorded
  below and consumed its authorization.

### Final Asa review of the installed-systemd harness — 2026-12-09

- Asa confirmed that pending Core/Leshy jobs are rechecked directly before
  removing `Restart=no`, and that final lifecycle evidence is read after optional
  synthetic-role cleanup. The report keeps the original operation ID/phase and
  updates the latest observation.
- Asa's last finding is fixed: when `RemoveTunnel` was attempted but no
  `OperationID` or final tombstone was obtained, evidence records
  `last_observed.phase=absent`, `outcome=unknown`, and whether staged adds remain.
  `cleared` is used only when a previously identified operation's tombstone is
  absent. Asa confirms this is adequate and absence is not treated as success.
- The exact host and Ubuntu `.51` syntax-check copies match at SHA-256
  `18bbe7f3d9f6573c65d6903afa8f02430dd88740f39e59cc4c534c6a5c0b41df`;
  VM-side `py_compile` passed. At this review stop point, the DNS preflight gate
  had not been resolved and the stateful scenario had not run. Later decision and
  run outcome are recorded below.

### Scoped DNS fixture in the systemd acceptance harness — 2026-12-09

- The tracked test topology confirms Leshy listener `127.0.0.1:15353` and DNS
  fixture upstream `127.0.0.1:15354`. The installed harness now starts the
  tracked fixture only for its run, verifies the existing generated config,
  requires system DNS disabled and a free stub port, and never rewrites VM DNS
  settings. A unique `.test` suffix receives deterministic A `203.0.113.10`;
  other names receive `REFUSED`. Before/after Leshy probes use distinct names and
  require that exact answer. The harness stops only its child process.
- The fixture regression suite passed 10/10 on Ubuntu `.51`, and VM-side
  `py_compile` passed. Its first invocation lacked `dnsq.py` in the temporary
  staging directory; after uploading that tracked helper, the complete suite
  passed. The host/VM hashes match: stub
  `bf3d286f7fc6341a6ff05922a1ef80be0394704e46cb8821dbf78161ad7aefa7`, fixture
  tests `1507c629f81da68cc7cb479980e1a64727dce5d93c5365c196dc96967dabe3b0`,
  harness `a4dd321d3c1c71f2acb43bc3e844616baf0166297301fb114d087c76bfef1513`.
- Asa reviewed the final changes and closed three issues: timeout result shape,
  DNS-label-boundary matching (including a literal-dot-in-label regression),
  and ownership checks for the same live fixture process after each probe. She
  approved one stateful run on `.51`, with normal preflight and no automatic
  retry. That authorization has since been consumed; the outcome and remaining
  harness work are recorded in the later section below. Live production DNS
  remains an independent open gate.

### Test DNS config decision and consumed stateful attempt — 2026-12-09

- User direction: prepare a semantically correct test config and ports; do not
  spend acceptance time tracing who last wrote the persistent upstream value.
  The test topology is Leshy `127.0.0.1:15353` -> owned scoped fixture
  `127.0.0.1:15354`; queries go directly to Leshy and system DNS stays disabled.
- Asa's decision: the tracked harness must create a root-only temporary Leshy
  config under `/run`, changing only listener and upstream while preserving
  managed-mode identity, auth paths, generation and all other render inputs.
  Core and Leshy must generate/read that same file. Temporary runtime unit
  overrides may redirect both paths but must preserve packaged dependencies,
  Core startup barrier and Leshy `ExecStartPre`. On success, prove the retirement
  tombstone and all jobs/lifecycle state are clear; stop both services; remove only
  the test path overrides; start Core through the packaged unit; verify standard
  paths, readiness and baseline state; then stop the fixture and remove the temp
  config. An ambiguous replay preserves its journal/operation identity and stops
  without retry. Live production DNS remains a separate open gate.
- Source confirms Core `serve` accepts `--leshy-config`; packaged Core and Leshy
  units otherwise use the fixed `/etc/kikimora/leshy/config.toml` path. The live
  Leshy unit also has its packaged `kikimora-dns-hooks.conf` drop-in, which must
  remain intact. The harness does not yet stage the temporary config or restore
  standard paths; this implementation is still required before another run.
- The single Asa-approved stateful run is consumed. Its scoped DNS preflight
  passed, then `CreateOpenConnectTunnel` returned `ok` but the synthetic role was
  absent from the returned Core snapshot. The run stopped before `RemoveTunnel`,
  systemd restart or retirement replay. Core/Leshy were not restarted; the fixture
  was stopped and UDP `15354` freed. A staged synthetic add remains in the
  lifecycle journal. Do not retry until that state is separately resolved and a
  new review authorizes a run.
- R8A remains the cursor. The test DNS path, staged-add resolution, remaining
  R8A rows, exact-candidate acceptance, purge/cleanup, Qt CTest and live
  production DNS are still open; Ubuntu is not production-ready.

Previous continuation snapshot (before installing the diagnostic retry build;
historical and superseded by the snapshot above):

~~~text
R8A source acceptance is GREEN on the Ubuntu VM: full Go tests, control race,
  vet, profile-journal rows, staged-add/retirement rows, strict generator and
  role-zone acceptance pass. This is source acceptance, not package closure.
R8B supporting VM matrices on the earlier source identity: selected-routes
  netns PASS; mode-transition failpoint matrix 27/27 PASS; managed dual-profile
  D1-D18 PASS; managed reboot matrix passed all seven boundaries with an actual
  VM reboot after each. These remain separate from issue #31 and need final-head
  reruns where the packet requires exact source identity.
Latest tracked issue #31 run on diagnostic source archive
  `cf38be67d2016e3698863c3261632919d3ab0d3bca4d2757ac1602fe0519a2d8`:
  G0/G1 PASS, G2 SKIP (one configured role), G3/G3b PASS, G4 PASS, G5 PASS,
  G6 PASS after two 45-second Leshy startup-gate timeouts and systemd retry,
  G7 PASS (TCP DNS while UDP/53 is blocked and after fixture revert), G8 SKIP
  (no second external VPN client). The tracked harness exited 0 in its
  non-release single-role mode; its SHA-256 is
  `a764d94e5b8ad7117b7b308f9786e841f3d45d12d6434315abb41a7a1a24cbac`.
The previous G4 blocker is resolved. Asa's invariant is implemented: first
  direct-owner reload remains unpublished-only; ConnectAll promotion has its
  own permit bound to role, zone, interface, publication generation and
  ToadGeneration. The empty-list render is checked as one exact `bypass` zone
  targeting the `fra-amnwg` publication; a role zone is required only when the
  checked routing snapshot is non-empty. The recovery journal completed through
  the normal path and is now absent; no route, checkpoint, or profile was
  manually changed.
The installed diagnostic package is version 1.4.0, not a release candidate:
  base commit `0f46ea0be350c1020a46adb53e3ed009117c5545`, pinned Leshy
  `b87fea8d0145f9c5261b9854f8af2ac659fc0695`, and .deb SHA-256
  `eeef3eb848ec63f41cedb845b84a92a156eb7e05468bea24444dc34375e7b893`.
  `go test ./internal/control` passed on the host and on `.51`. The VM harness
  output is retained at
  `/var/tmp/kikimora-r8b-final-acceptance-20261206-v7-harness.log` and
  `/var/tmp/kikimora-r8b-final-acceptance-20261206-v7-run`.
Application egress is now proven on `.51`: an unprivileged `curl` to
  `https://api.ipify.org` returned HTTP 200 and public IP `72.56.119.116`;
  curl connected to `8.47.69.0` from tunnel address `10.8.1.4`, and
  `ip route get 8.47.69.0` selected `kk-fra-amnwg`. At the post-run check,
  Core, Leshy and the DNS owner were active; `fra-amnwg` was Ready with a
  connected handshake and two active selected routes.
After v7, a separate diagnostic marker restart reached `leshy.service`
  `NRestarts=5`; Core recovered with `NRestarts=0`, and Core, Leshy, aggregate
  state, and role state are currently Ready/active. The role status still
  carries `selected-route integrity: ... unauthorized park row` as its last
  diagnostic. A fresh live kernel read shows only the expected unicast routes
  for `8.47.69.0/32` and `8.6.112.0/32`; route lookup and HTTPS egress still use
  `kk-fra-amnwg`. This LastError alone does not establish a current kernel
  conflict or active quarantine: `SetRoleDiagnostic` records LastError without
  changing role state. Before accepting route recovery, capture one coherent
  exact snapshot of kernel rows, selected-route registry, durable checkpoint,
  publication/generations, route authority, pending recovery and quarantine.
  If quarantine is active, use the product's full-snapshot retry path; if
  ownership is clean, require a healthy validation report to clear LastError.
  Do not manually alter routes or checkpoints.
Latest exact readbacks show route authority ready, healthy role validation,
  two registered/active selected routes with zero parks, and a durable
  checkpoint whose two Desired/Owned identities match the live unicast kernel
  rows. HTTPS egress still uses `kk-fra-amnwg`. `RetryRole` was not invoked on
  the installed VM package. The read-only status does not expose whether the
  in-memory integrity quarantine remains set; the old `LastError` alone cannot
  establish that state. The source fix makes the shared exact
  `PlanSelectedRoute` proof read-only, reserves one managed recovery task, and
  runs `Validate -> RestoreSelected -> ObserveRestoration` without committing
  Ready. The manager verifies current publication and identity, then atomically
  commits the next product publication generation and Ready state while the
  selected-route admission lock is held; only that successful finalization
  advances the route generation and opens admission. A new regression blocks at
  `ObserveRestoration`, proves the product stays Recovering and Ensure is denied,
  and proves a failed final commit leaves generation/freeze unchanged. Duplicate
  retries join the reservation; stale identity, missing publication, and foreign
  parks keep admission closed. Host `go test ./internal/core ./internal/control`
  and focused control race tests pass. The correction is included in diagnostic
  `.2` on `.51`, but that package is not a release candidate; `RetryRole` was not
  invoked, so its candidate-level recovery verification remains open.
G6 passed on the latest `.2` run with no Leshy retry, but a preceding run on the
  same package failed after five startup-gate timeouts and 180 seconds. Restart
  reliability remains OPEN; repeat with the corrected tracked timeline before
  claiming it stable. G2 is skipped, so issue #31 is not a complete release
  acceptance run. R8B still requires the remaining failure-injection,
  serialization, restart/reboot, leak, and exact-head D1-D18 rows; G2 needs a
  second working managed role. External VPN-client handoff is deferred future
  scope and is not a managed-role acceptance gate.
R8C -> P1R2 -> X1R2 remain before native C8R; none is accepted by inference
  from an earlier source head.
W6.3 visual comparison is GREEN on VM Qt 6.10.2 under the operator-accepted
  SDK-version risk; the project pin remains Qt 6.8.3. `ui-visual-state` passed
  11/0 against restored goldens.
GitHub has no 1.5.0 release or matching tag as of 2026-12-06; the latest published
  release is 1.4.0. The host worktree is dirty, and the passing diagnostic
  snapshot is not release evidence. W6.6 exact-candidate install/upgrade/purge
  and W6.7's installed 26-step GNOME/Wayland journey remain OPEN. The exact
  candidate's own purge result must prove Kikimora-owned cleanup before any
  manual intervention.
Use the existing Ubuntu VM at `192.168.1.51`; do not create a disposable VM.
  Discovery still returns fallback `.74`, so pass explicit `--host` or set
  `KIKIMORA_UBUNTU_VM_HOST`. All non-unit acceptance tests run only on this VM.
Ubuntu production readiness is not confirmed. A live read on `.51` at 10:04 UTC
showed diagnostic `.6`, Core and Leshy active/running with
`NRestarts=0`, and 1.1 GiB free (93%). Discovery still returns the documented
fallback `.74`; the canonical helper succeeds with explicit `--host
192.168.1.51` as `greymouse`. The `.6` G6 trace remains a failure: after marker
restart, startup was ready but route authority was closed, the Leshy gate said
`permit-absent`, selected routes stayed parked and the role awaited an AWG2
handshake. Three 45-second Leshy start-pre attempts timed out. The VM helper's
stdout reader timed out before it returned the harness exit status, so `.6` is
not a passing harness result. Debug-capture cleanup succeeded; protected profile
and bypass hashes matched their baseline. The trace still does not establish why
Core route proof remains closed or prove a Leshy/handshake dependency cycle.

A later tracked diagnostic on the same VM (`diagnostic1`, 12:19–12:20 UTC)
again failed G6. G0/G1 and G3–G5 passed; G2 was skipped because only one role
was available. The installed `1.4.0+diag.20261206.8` package includes and
exercised the Core startup barrier. Core reported `Leshy startup gate did not
become ready within 1m15s`; the barrier correctly kept Leshy's systemd start
closed while route authority was false. The last timeline sample said the AWG
role awaited a handshake, but the selected-route debug trace later records a
healthy handshake and validation followed by repeated `selected routes still
parked`. G7 was not reached. Evidence is retained at
`/var/tmp/kikimora-r8b-awgtrace-diagnostic1`. Cleanup restored
`Restart=on-failure`, removed all Core drop-ins, and left Core and Leshy active.

Source tracing found the missed step in ordinary replacement startup:
`scheduleValidation -> ValidateRole -> activateReadyRole` observed restoration
after endpoint publication and Leshy resync without first calling
`RestoreSelected`. The tracked control regression now requires
`RestoreSelected -> ObserveRestoration`, checks a failed restore keeps the role
recovering with its park, and the host `go test ./internal/control -count=1`
passes. This source fix has not yet been built or installed on `.51`; G6 remains
open until the tracked VM run passes.

Leshy itself was present and answered the harness's local DNS query. Its system
DNS integration was intentionally disabled (`Active Leshy DNS interface:
none`), so the run did not prove system DNS routing or G7's tunnel-bound
DNS/HTTPS behavior. The `1.1.1.1` address was a one-off direct-TUN DoH endpoint;
system DNS was still pointed at router `192.168.1.1`, not Leshy. The full VM
CTest matrix passed 12/12 on Qt 6.10.2; the project Qt pin remains 6.8.3.

Historical host/VM status before the 2026-12-09 exact-source runs: host
`go test ./...` timed out after 600 seconds, and the full VM suite was then
unverified after disk pressure and a helper SSH timeout. This status is
superseded by the exact-source evidence below. The dirty worktree still has no
frozen release candidate. G2/G8 fixtures, the remaining exact-head R8B matrices,
R8C/P1R2/X1R2/native C8R and exact 1.5.0 acceptance remain open. The exact
candidate must still prove W6.6 install/upgrade/purge cleanup and all 26 W6.7
GNOME/Wayland steps. A finish date is not supportable until the remaining gates
pass on one identified source/build.
~~~

### Current execution plan

Latest exact-source and Ubuntu review status (2026-12-09):

- At test time, the source archive was prepared from the dirty worktree based on `803b154f7a9eacb1a348a2ba0e7b0144cd039fb6`; its SHA-256 is `0b1211e183398db920de95e241dd25131cd641a16ac4dba54dd0231f8790f470` (872 entries, excluding local credentials/scratch and known unrelated root images). It is not a clean commit or release candidate.
- On Ubuntu `.51`, `go test -p=1 -count=1 -timeout=600s ./...`, `go vet -p=1 ./...`, and `go test -race -p=1 -count=1 -timeout=600s ./internal/control` passed on this archive. The earlier race failure was on snapshot `ab02c006…`; the eight reported tests passed under `-race` on `0b1211e1…` after the fix. The race was an unlocked diagnostic read of `current.enabled` in `Manager.wait`; the fix snapshots that scalar under `m.mu` and leaves writer/recovery behavior unchanged.
- The tracked `managed-leshy-routing-netns.sh --suite full` passed rows 1–18 on the same extracted source snapshot: `MANAGED-LESHY ROUTING SUCCESS (full suite): PASS`, exit 0. Harness SHA-256 `403712436871c266ffa1c651606fd2bed46ef93b007bb7bffa6e62703179854e`; captured log SHA-256 `9e95b2bbf47b221bea5b6af5a2d124ab2187b1ce1c7d6e4f97dc7c44feadde6c`. Built tagged Core SHA-256 `e592ddded11d2fd47cb41c2681f982d3869726937c54121329bbe11fa086054c`, ready-toad `19791253719fc785dae5687c7fc39353f7627da7fb8bf1878becbc8fc2d376d08`, routeprobe `f775d721691c49b1cdcbb43b4b98e8436a18b327eb9115a03ca01300fa32ffc3`, and pinned Leshy `ab5b68411d73ca56cc14bb160e53e4fceb9fed7c1dafcdf1cef185b27014a17e`.
- Asa reviewed the `Manager.wait` fix and exact-source managed-Leshy evidence. No regression was found in that reviewed scope; rows 12–16 do not need another fix or rerun without a new change or failure. This was not a review of the entire dirty worktree: desktop/UI, packaging, platform and the rest of the large control diff remain outside the review. The live post-cleanup check found Core and Leshy active, no test netns, and the default route unchanged via `192.168.1.1`; no package, installed Core binary or VPN profile was changed.
- R8A remains the cursor until its remaining mandatory rows are reconciled against already-recorded evidence. Continue with only missing rows on a frozen identified source snapshot; do not treat these Go and managed-Leshy results as Ubuntu production readiness. See the 2026-12-09 entries in the audit packet and execution log.
- Input reconciliation against the Ubuntu archive SHA `0b1211e183398db920de95e241dd25131cd641a16ac4dba54dd0231f8790f470` found 872 paths and exactly three differences, all documentation; the other 869 code/test/harness inputs matched byte-for-byte. After that comparison, only `toad/internal/config/create_profiles.go` and the new `toad/internal/config/profile_undo_test.go` were overlaid on the VM. Their local/VM SHA-256 values match (`821d88a5…` and `32b94429…`). Ubuntu `go test -p=1 -count=1 -timeout=600s ./internal/config ./internal/control` passed on that two-file overlay. The earlier full Go, vet, control-race and managed-Leshy rows 1–18 remain attributed to archive `0b1211e1…`; they were not rerun or silently extended to the overlay.
- Asa reviewed the new profile-composition crash test and recommends keeping implementation paused. Six VM crash cutpoints passed: after each of four composition file writes, after `desired.json`, and after the committed marker. Prepared recovery restored exact bytes/modes and consumed the journal; committed recovery preserved the new composition; recovery was idempotent. Asa found no correctness regression in the reviewed scope. One test-maintenance risk remains: cutpoint 5 is selected by a write counter, so a future additional transaction write could shift it before `desired.json`; when next editing the test, bind that cutpoint to the expected path. This review is scoped to the cited hook/test and manifest/evidence; it is not a review of the entire dirty worktree.
- The manifest identity question is closed for the 872-path pre-overlay comparison. R8A remains current. Next resume with the remaining committed-marker outcome/cleanup and API/snapshot/settlement assertions, then reconcile the other uncovered R8A rows; do not repeat the nine-phase retirement matrix or broad green gates without changed inputs or a new failure. This is a review stop, not Ubuntu production readiness.
- Follow-up on 2026-12-09: the crash matrix now selects its four composition-write boundaries by exact path and keeps `desired.json`/committed-marker boundaries explicit. The profile-composition tests now cover API/snapshot/settlement outcomes for prepared rollback, confirmed commit, unresolved outcome, rollback failure, cleanup retry, active `SetTunnelProfiles` removal, and an inactive-profile move. Host and VM hashes match for the three-file overlay: `create_profiles.go` `821d88a5…`, `profile_undo_test.go` `659976f2…`, and `profile_composition_commit_test.go` `652a0e47…` (full hashes in the audit packet and execution log).
- On Ubuntu `.51`, the six focused crash/commit/recovery cases passed, then full `./internal/config ./internal/control` passed. After adding the two final `SetTunnelProfiles` cases, both passed in a separate targeted run; the full packages were not repeated after those additive test-only changes. `gofmt -d` and `git diff --check` are clean. The package and focused results are limited to this partial VM overlay; the earlier broad Go/vet/race/managed-Leshy PASS remains bound to archive `0b1211e1…`.
- Asa's bounded review of the updated cutpoints and profile-composition outcome/API assertions is complete with all three assertion findings addressed and no additional finding in that scope. R8A remains current; managed-add/retirement replay and cleanup, desired/default consistency across startup/runtime, exact-current-tree acceptance, and downstream R8B → R8C → P1R2 → X1R2 → C8R remain open. No package, installed Core binary, service configuration, or VPN profile changed.
- Based on Asa's review, tests prove marker-hook invocation count and prepared phase, exact injected failures, route-authority closure plus refusal under the recorded blocker, and an inactive-move journal sentinel that remains untouched. Eight focused profile-composition tests pass on VM `.51`; full packages were not repeated after these test-only edits. Hashes and Asa's scope boundary are recorded in the audit packet and execution log.
- Final Asa review accepted the journal-path directory sentinel: the inactive API move succeeds, the exact sentinel remains a directory, marker/cleanup hooks are not called, and desired/process/epoch remain unchanged. All three assertion findings are closed in this reviewed scope; eight focused profile-composition tests pass on `.51` against test SHA `01783ceb…`. R8A remains current and Ubuntu production readiness remains open.
- Managed-add replay follow-up on 2026-12-09: three focused prepare/enroll/replay tests pass on Ubuntu `.51` after forcing stage cleanup to fail after marker commit, then constructing a fresh Manager from the persisted marker, lifecycle record, active TOML and restored stage bytes. The retry plus a second successful replay invocation leave the final marker and generated Leshy zone present once and clear the stage/add record. The test fixture reinitializes auth-key and generation metadata and uses fresh runtime paths, so it does not prove full production runtime restoration or a hard power-loss cutpoint. Asa's bounded review confirmed this evidence and its limits; host/VM test SHA-256 is `a7b8f88625ef91dfd86d89926d1eb688a1cc224fa0df230e5574a4c1d98720ec`. This closes only the staged-add marker/cleanup retry slice; retirement replay and the other R8A residuals remain open.
- Staged-add admission follow-up on 2026-12-09: six rejection cases assert duplicate-zone, unreferenced stage TOML, valid-TOML digest mismatch, zone mismatch with matching digest, activation mismatch and mode-generation mismatch. Startup preparation returns no usable path list, preserves the add witness/stage path and marker zones; the unrelated TOML is not copied to the active config set. Four focused lifecycle tests pass on Ubuntu `.51`; latest host/VM test SHA-256 is `9339b0ce52156558fcabac06fa5473bdc98c31eff8484d0856e8f60f3baa640b`. Asa confirmed these assertions and the recorded limits. This closes the listed staged-add rejection cases only; retirement and other R8A residuals remain open.
- Managed-retirement live retry follow-up on 2026-12-09: after the fixture's resource driver completes cleanup but reports an injected error, a second `RemoveTunnelCtx` in the same Manager reuses the tombstone's exact `OperationID`, completes cleanup, removes the tombstone, unloads `retiring` and keeps sibling `keep` loaded. Ubuntu `.51` passed the focused retry, crash/restart matrix, reload-failure retry and resource-proof tests. Host/VM test SHA-256 is `f974d1e5955adfad0f345085805676c328a44e6a939d22b8f57e4a1ad4c17cfd`. Asa found and the test fixed a generic call-count assertion; the final review confirmed both release attempts target `retiring` and found no remaining gap in this slice. This proves same-Manager retry after an error returned after successful fixture release; it does not prove a partial kernel cleanup failure or production-state restoration. R8A and Ubuntu production readiness remain open.

Historical execution evidence snapshot (2026-12-08 02:53 UTC; superseded for
the then-latest source tests and live state by the 04:01 continuation below):

Historical exact-source and live-VM status:

- The earlier 01:09 source archive was `b5aa85de2748b07737f8bf2f92268084bc6a99e42f671704e81d360bb2f3a50e`, based on `0b533db06a3dd1247846a5b05b59969917d36d28` and pinned Leshy `b87fea8d0145f9c5261b9854f8af2ac659fc0695`. It was a dirty-worktree source snapshot, not a clean release commit.
- On Ubuntu `.51`, `go test -p=1 -count=1 -timeout=600s ./...` and `go vet -p=1 ./...` passed against that earlier snapshot. The test log SHA-256 is `631e220d5e9145a1eed28395b2728cd40afb2d0914eda8a5f5f7e73f8423676d`; the vet log is empty (SHA-256 `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`). A first parallel `-p=2` run stopped at tmpfs quota errors while linking; the sequential rerun passed.
- That earlier snapshot's `selected-routes-netns.sh` passed on the Ubuntu kernel (harness SHA-256 `a3b95faec04048d5f319f67c74ce230b9e924c8f0f0576776a144eab3f3817d6`). The mode-transition matrix passed 27/27, G4 actual-reboot matrix passed 7/7, D1-D18 passed 19/19, and packaged Core start-limit v6 passed without installing the candidate. Start-limit evidence is `/var/tmp/kikimora-r8b-core-startlimit-20261208-v6/run.log` (SHA-256 `2fb8b0361b0a16b6df0ded25c296b3c14ae0b11473f52d6781faf38532676f50`); five unique Core invocations were recorded in each case and systemd denied the sixth start.
- The built diagnostic `.deb` is version `1.4.0`, SHA-256 `7ef4bc82f155ea6b0854c404cd97e00214642b32b977416ba31cac9f4363ed48`. The VM still has `1.4.0+diag.20261207.12`; its build info points to source base `28ea40a4cd1f87f54117f95208058a438e2f4eff` and snapshot `cccb7c04c534c76a255ca8d0dbcc36726a09676766a742dc7712ed90dd8863f8`, and its Core binary hash differs from the candidate. Do not install or downgrade to this `.deb` as if it were the exact candidate.
- Read-only GitHub release lookup at 02:53 UTC still returns `1.4.0`; remote `refs/tags/1.5.0` is absent. `packaging/common/version.sh` reads `VERSION` directly and the Linux builder has no supported version override. Per Asa's decision, do not repack or downgrade to force an upgradeable diagnostic version; leave installed-package acceptance open until an appropriate exact candidate exists.
- Latest live read at 02:53 UTC: Core Ready, aggregate Recovering, and `fra-amnwg` Recovering while awaiting an AWG2 handshake; Core and Leshy services are active. System DNS is still `192.168.1.1` and `fe80::1` on `enp0s3`; `kk-fra-amnwg` has no DNS scope, and the default route is through the LAN router. No test network namespace remained. The last recorded protected `/etc/kikimora` tree hash was `5baa539f4da37199896f9409deafdacc2a65e80f59577d48d48e0a7de2c503e0`; this continuation did not intentionally modify that tree.
- G2 is still open pending the operator's OpenConnect password. No empty-password attempt was made. G6/G7 tunnel and DNS/egress proof still need a live AWG handshake and the exact installed candidate; this run does not close either gate.
- After the ConnectAll all-off fix, the current dirty source tree was retested from `/var/tmp/kikimora-r8b-source-v2-20261208` on `.51`. The local and VM copies match for `control.go` (`5516f1cb3c94eba1eea2d5d20bbf7159a80888748b0eba4130ddea6fe3f175ee`), `control_test.go` (`d89fd225c10e42a9fad235e8028df69ff063489db6f5776046bc4aecc7683da5`), `profile_switch.go` (`5598934e90117935dbf1fcab033fdbdcfc53f033563f9df1dc17034fc298d312`), and the OpenConnect interop harness (`1a937ffd97475431b8411eca80aa7d176c59095a699cb8b647e9a181fae6585f`). Full Go tests, `go vet`, `go test -race ./internal/control`, and the synthetic OpenConnect interop harness passed before a gofmt-only indentation correction; after that correction `gofmt -d` was clean and the focused ConnectAll regression passed. These remain dirty-source checks, not candidate acceptance.
- Qt 6.10.2 build passed. The required UI runner passed all 11 suites with zero skips, including the DPR2 accessibility run; `ui-visual-state` passed 11/11 as `greymouse`. The separate root-owned aggregate CTest run was 11/12 because root rendering differed from two visual goldens; its normal-user rerun passed. The accepted VM SDK risk remains recorded and the project Qt pin remains 6.8.3.
- Removed only the completed tests' exact `/tmp` build/cache paths. The installed package remains `1.4.0+diag.20261207.12`; `/tmp` has 1.2 GiB free and the root filesystem remains at 97% with 441 MiB free. No package install/purge or protected-profile change was performed.

Previous continuation (2026-12-08 04:01 UTC, existing Ubuntu VM `.51`):

- Created and verified a deterministic dirty-source archive from base `188a86faeb8172da7b7e045dd0ffa413f745bfc8`, with pinned Leshy `b87fea8d0145f9c5261b9854f8af2ac659fc0695`. Archive SHA-256 is `3632238c24505bd50cd12c619140dbee7d0fa5495d8fa80a30391e1175a4e9ec`; manifest SHA-256 is `729f4b636d6568d17b391662f95d5dcec3c207a23c9b185fe8fad71155b9ff3a` (865 entries, 27,412,480 source bytes). This identifies tested dirty bytes, not a clean commit or release candidate.
- On that snapshot, the full Go suite and `go vet -p=1 ./...` passed. `go test -race -p=1 -count=1 -timeout=600s ./internal/control` passed in 83.471s. Logs: `/var/tmp/kikimora-r8b-current-20261208-tests/full-go-rerun.log` (SHA-256 `0c9e4cd501f1013c41da7366b989dc2b9ec59d30f494d1054e61a8cf204e5b11`), `control-race.log` (`f73ac38adfc8a2d1fb4ccf2a37aad88b4b13e7ed1e77b1aff560c92a15546bb3`), and empty `go-vet-rerun.log` (`e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`).
- The exact-snapshot Toad acceptance evidence now includes mode-transition crash/reboot `27/27` (log SHA-256 `cbbdfef8a3a08e8bd0edfa01f344dbb6718219e348b7a13d9be05120e079a27d`), managed dual-profile D1-D18 (all pass; log `c15a56b3f94bd0a7861585bd58be5f856df1a94dd8aaaaaf6ef839c32e68f189`), G4 actual reboot `7/7`, and selected-routes kernel namespace acceptance (pass; log `56d581c85d5566722bcdf836e330ff2ddaf52fe0786eacec9d0d0229c3b851bc`). G4 and harness paths/hashes are recorded in `docs/toad-steps/09g-execution-log.md`.
- The tracked synthetic OpenConnect interop test passed both as a direct Toad role and through Kikimora Core, using only a local `ocserv` and synthetic network namespaces. Both runs proved payload transfer and underlay recovery; logs have SHA-256 `40522dfcc925b47a0e8a23a9a8c5764f904a4644a31089e0aa7f0c94153e1703` and `349c91e4dc51fba34076bccba7b6532937118f6aa79aa6ad8cdf9c42961b9bff`. This is not a connection to `ve.ad-tech.ru` and does not close real-profile G2.
- Latest live read: package remains `1.4.0+diag.20261207.12`; Core reports Ready, while aggregate and `fra-amnwg` remain Recovering awaiting an AWG2 handshake. Core, Leshy and the Leshy DNS owner units are active; no test netns remains. System DNS mode is still disabled, so `resolvectl` points to `192.168.1.1`/`fe80::1` on `enp0s3`, and the default route is direct through `192.168.1.1`.
- A new 35-second passive capture observed 42 outbound UDP packets to the configured AWG endpoint and zero inbound packets; it wrote no packet file and does not prove that the remote server is down. No VPN profile or package was changed. Removed only this continuation's exact test-binary directory and the generated Go build cache; root free space recovered from 84 MiB to 603 MiB (96% used). The protected W6 backup was untouched.
- G2 still awaits the operator's OpenConnect password. G6/G7 still lack an AWG handshake and tunnel-bound DNS/HTTPS proof. No upgradeable exact 1.5.0 candidate is available, so W6.6 install/upgrade/purge and W6.7 GNOME/Wayland journey remain open. R8B is not declared complete; R8C/P1R2/X1R2/native C8R and Windows/workstation/publication acceptance remain downstream. Ubuntu production readiness is not confirmed.

Previous continuation (2026-12-08 04:51 UTC, existing Ubuntu VM `.51`):

- Fixed the R8B dual-stack readback failure: Linux canonicalizes a direct IPv6 endpoint route to `scope global`; the target now uses that family-specific scope while preserving strict exact ownership matching and IPv4 `scope link`. The updated diagnostic source archive and complete test evidence are recorded in `docs/toad-steps/09g-execution-log.md`.
- On the updated source, the tracked isolated Toad suite, selected-routes acceptance, orchestration acceptance, full Go suite, control race suite, `go vet`, and the focused netlink regression all passed on `.51`. The real installed package and profile were not changed.
- The live VM remains Core Ready with `fra-amnwg` Recovering while awaiting an AWG2 handshake. System DNS remains deliberately disabled, so the resolver/default route use router `192.168.1.1`; no Leshy DNS interface is active. No test namespaces remain.
- R8B is still open for live managed-role coexistence and installed-candidate recovery/DNS/egress acceptance. No upgradeable 1.5.0 candidate exists, so W6.6/W6.7 remain open; R8C/P1R2/X1R2/native C8R and the later Windows/workstation/publication gates remain downstream. Ubuntu production readiness is not confirmed.

Acceptance run (2026-12-08 05:36 UTC, existing Ubuntu VM `.51`):

- Tested the exact dirty source archive recorded below (`a720a8957834460b66cdeba4704dc12894185310379ed30408c249092869f7e0`; base `188a86faeb8172da7b7e045dd0ffa413f745bfc8`, pinned Leshy `b87fea8d0145f9c5261b9854f8af2ac659fc0695`). Mode-transition crash matrix passed 27/27, managed dual-profile D1-D18 passed, and the seven actual G4 VM reboot boundaries passed. Staging and diagnostic release packaging tests passed.
- The packaged Core start-limit harness passed both cases: five consecutive failed starts were rate-limited, and one successful activation followed by four failures was also rate-limited at the sixth start. The transient unit ended `Result=success`; configuration, resolver, default-route and service snapshots were identical before and after. The test-only `1.4.0` diagnostic `.deb` was not installed. Logs and hashes are in `docs/toad-steps/09g-execution-log.md` and `/var/tmp/kikimora-r8b-start-limit-20261208`.
- Current live read: installed package remains `1.4.0+diag.20261207.12`; Core is Ready, while aggregate state and `fra-amnwg` are Recovering awaiting an AWG2 handshake. Core, Leshy and the Leshy DNS owner units are active. System DNS mode is disabled, so no Leshy DNS interface is active and tunnel DNS/HTTPS egress is not proven. No VPN profile or installed package was changed.
- Removed only the completed run's generated `/var/tmp/kikimora-r8b-scope-fixed-dist` package outputs and `/var/tmp/kikimora-r8b-scope-fixed-bin` test binaries after recording their hashes; source snapshot and logs remain. Root has 573 MiB free and `/tmp` 1.7 GiB free.
- G2 still needs the operator's OpenConnect password and live managed-role coexistence/sibling-isolation proof. G6/G7 still need an AWG handshake and tunnel-bound DNS/HTTPS proof. No exact 1.5.0 candidate is available, so W6.6 install/upgrade/purge and W6.7 GNOME/Wayland acceptance remain open. R8B is not complete; R8C/P1R2/X1R2/native C8R and later Windows/workstation/publication acceptance remain downstream. Ubuntu production readiness is not confirmed. External-client handoff remains deferred future scope.

### Read-only audit (2026-12-08 06:01 UTC)

- The canonical helper still discovers the documented `.74` fallback; SSH works
  when explicitly directed to `192.168.1.51` as `greymouse`. `kk status` reports
  Core Ready, aggregate Recovering, and `fra-amnwg` Recovering while awaiting an
  AWG2 handshake. The peer route is via `192.168.1.1` on `enp0s3`.
- `resolvectl dns` reports `192.168.1.1 fe80::1` on `enp0s3` and no DNS server on
  `kk-fra-amnwg`. This is the expected baseline while Leshy system DNS is
  disabled; it does not demonstrate DNS through the VPN. No VPN profile or
  installed package was changed.
- A fresh read-only remote-tag lookup still found no `1.5.0` tag. The source
  worktree remains dirty, so there is no frozen candidate SHA or immutable
  release artifact.
- W6.7 still has a substantial implementation gap independent of the missing
  candidate. The current uncommitted harness work adds AT-SPI autostart toggles
  around the first-run and post-reboot paths, but does not yet automate the
  required 26-step profile, role, restart, reboot, route-checkpoint, and
  DisconnectAll journey. W6.7 cannot pass until that driver and its isolated AWG
  reference-peer fixture are complete and run against the exact candidate.

### W6.7 fixture decision (Asa, 2026-12-08 06:17 UTC)

- A local AWG reference peer is acceptable for W6.7; a second real provider
  profile is not required. Keep the candidate package, Core, GUI, and GNOME/Wayland
  session in the normal VM environment. Put only two independent reference peers
  in dedicated network namespaces connected through isolated veth pairs.
- Import profiles A and B through the GUI with the same selected destination
  address and distinct peer responders. After each switch, verify the responder,
  selected-route checkpoint, and kernel route; capture that no direct-path window
  occurred. Keep the LAN default and SSH route unchanged and send no fixture
  traffic to external networks.
- Recreate reference peers after reboot from a protected synthetic fixture
  manifest. At teardown, remove only fixture objects and verify no fixture
  interfaces, routes, rules, or DNS settings remain. Keep the real profile backup
  until the journey and post-reboot checks finish.
- The VM wrapper checks that the protected recovery directory exists and is not
  a symlink before destructive fresh-state cleanup. Current uncommitted W6.7
  harness work adds UI-driven autostart on/off transitions: fresh first-run
  enables through AT-SPI, post-reboot `on` observes GNOME launch then disables
  through AT-SPI, and the next reboot's `off` phase observes no launch. Direct
  shell creation of the product autostart entry was removed. On `.51`,
  `bash -n`, ShellCheck, Python compilation, and the focused fake-AT-SPI
  autostart on/off driver test passed. The protected directory passed
  metadata-only existence/non-symlink checks, and the synthetic keygen helper
  passed manifest/permissions checks. These are preparation checks only: the
  live installed GUI, reference-peer namespace lifecycle, full W6.7 journey, and
  exact candidate execution remain open. Real OpenConnect G2 and AmneziaWG G6/G7
  acceptance stay separate.

Amendment (2026-12-11, on the operator's instruction to continue autonomously):
the client payloads now carry `AllowedIPs = 0.0.0.0/0`. In managed mode the
default-route row means "resolved names go through the role", and the client
device encrypts only what its AllowedIPs cover, so a payload limited to
`10.88.0.0/24` could never carry a resolved name - rows 11-14 had no observable
marker. This is safe for the host because the product installs no route from
AllowedIPs and routes by name: on `.51`, with the payload at `0.0.0.0/0`, three
public names were answered `peer-A` without `--interface`, the host default
route and the LAN path were byte-identical before and after, and no `default`
route through `kk-role-a` existed. The peers also answer any HTTP request on
port 80 with their own marker, so a resolved name and `10.88.0.1:8080` return the
same answer. Every journey harness that uses the fixture must assert the host
default route and the LAN path, not rely on this paragraph. The fixture's own
selftest still proves the handshake against the payload parameters.
### 2026-12-08 07:19 UTC — current-snapshot VM UI and resolver audit

- The host unit suites passed on the current dirty source: `go test ./...` from
  `toad/`, plus race runs for control, routing, and Linux netlink. These results
  do not identify a frozen release candidate.
- Built and tested the current host snapshot on `.51` with Qt 6.10.2 from
  `/dev/shm` (the installed VM checkout is stale at `5766d6c`; it was not used).
  The source archive used for the full desktop run had SHA-256
  `4cd9b9309169fab384e779af67f0eb5d6e6cf28bde0fd98f04924adfde990522`.
- Fresh `sudo -n true` succeeded; older notes that root authentication was
  unavailable are superseded by this run.
- The required desktop runner passed all 11 suites and its DPR-2 accessibility
  rerun: 168 QtTest cases passed, zero failed or skipped. The real-core UI and
  mutation-matrix suites initially failed as the unprivileged user because their
  live route fixture needs `CAP_NET_ADMIN`; rerunning the required runner as root
  passed. Before/after snapshots of links, IPv4/IPv6 routes, and IPv4/IPv6 rules
  were identical.
- `ui-visual-state` first failed before setup because this VM's `/tmp` is
  root-owned mode 0755 and `QTemporaryDir` could not create files there. CTest now
  points that test's `TMPDIR` at its writable build directory. After reconfigure,
  `ui-visual-state` passed as `greymouse` without an environment override. The
  earlier aggregate-state failures also passed in the full privileged runner.
- The run used the dirty host source snapshot; it did not install or change the
  package or VPN profile. `kikimora-core` and `leshy` remain active, installed
  version `1.4.0+diag.20261207.12`. `fra-amnwg` still awaits an AWG2 handshake.
  Current system DNS is the router (`192.168.1.1`, `fe80::1`) on `enp0s3`; the
  AWG interface has no DNS server and the active profile default is `direct`.
  The diagnostic resolved `api.openai.com`, but its route used the router, so it
  is not tunnel DNS or VPN egress evidence. This VM did not report `1.1.1.1` in
  the inspected resolver state.
- Root still has only about 521 MiB free; build outputs stayed on `/dev/shm`.
  No exact 1.5.0 candidate exists, G2 still awaits the operator password, G6/G7
  remain open, and the full W6.7 driver and isolated reference-peer lifecycle
  remain unfinished. Ubuntu production readiness is not confirmed.

The following bullets record earlier 2026-12-07 evidence and remain useful only
as historical run records:

- The installed diagnostic package was `1.4.0+diag.20261206.9`. Its tracked
  single-role G6 and G7 fixture checks passed. At that time G2 still needed a
  second managed role and no second AWG profile was available. The subsequently
  supplied OpenConnect `oc` fixture is prepared locally but not live-tested, so
  G2 remains open. This snapshot recorded G8 as open; the current scope decision
  below defers external-client handoff as future work.
- The installed package build info reports source snapshot
  `f514b29a143e79c13fe3eb1eb29f3343ec1d3ea6d4bae9ab5b3905222e4d30e4`, base
  `0f46ea0be350c1020a46adb53e3ed009117c5545`, and pinned Leshy
  `b87fea8d0145f9c5261b9854f8af2ac659fc0695`. The Go/race rerun used a different
  snapshot, `ec32887e9fb779dd8441d2a58e95b131481069cac42d534d4466354f2351bdb1`;
  equivalence is not established, so that PASS cannot certify installed `.9`.
  The separate issue #31 runtime results on `.9` did run with live Core and Leshy.
- The tracked dual-profile D1-D18 matrix was rerun on source snapshot
  `ec32887e9fb779dd8441d2a58e95b131481069cac42d534d4466354f2351bdb1` against
  the pinned installed Leshy and passed. The installed `/etc/kikimora/leshy`
  digest was unchanged. The Core mode-transition crash/reboot matrix passed
  27/27 on its earlier identified source and still needs exact-head revalidation.
- Leshy system DNS was explicitly enabled for a separate end-to-end check:
  `leshy-dns0` resolved `chatgpt.com`, ordinary HTTPS returned 200, and ordinary
  egress used the AmneziaWG public IP. DNS was then disabled again, restoring the
  baseline router resolver. The earlier router DNS observation was from the
  disabled baseline.
- All seven G4 actual-reboot cases passed: `prepared`, `config-written`,
  `marker-written`, `generation-committed`, `selected-active`, `park-applying`,
  and `park-retiring`. The user restarted the VM after the transport outage;
  both pending verify phases then passed. Final live check: Core, Leshy and the
  Leshy DNS service active; Core/aggregate/AmneziaWG role Ready; Core and Leshy
  `NRestarts=0`. The AmneziaWG profile and bypass hashes match their baselines.
  Root has 1017 MiB free (94% used).
- The G4 snapshot source SHA is
  `ec32887e9fb779dd8441d2a58e95b131481069cac42d534d4466354f2351bdb1`; harness
  SHA is `7793cd8ebef883facfbdf911ef61e40deaf3f204106851b3a46b9c4fd49e6341`.
  The exact-snapshot D1-D18 harness SHA is
  `cfd88b2582df7b5bef2dda9700c90074ed2e1fdf1070d86135d71ec86c0bc560`.
  D1-D18 and mode-transition evidence is retained in the VM run directories
  recorded in `docs/toad-steps/08d1-execution-log.md`.
- The broad Ubuntu Go-suite recheck is now green on snapshot `ec328…` with the
  startup-observer fixture correction (fixture SHA-256
  `a6f7774a4cda53f09d8f7b3cba63813792d4ee4ca1d43555494f7bc107d7abcb`):
  `go test -p=2 -count=1 -timeout=600s ./...` exited 0; all packages passed or
  reported no test files. The full `TestRunServeDirectOwnerConnectRoleStartupRecovery`
  matrix passed all five cases, and `go test -race -count=1 -timeout=600s
  ./internal/control` exited 0 in 84.653s. Logs and exit marker are
  `/var/tmp/kikimora-r8b-control-race-ec328-20261207.log` and
  `/var/tmp/kikimora-r8b-control-race-ec328-20261207.exit`.
- The 90-second timeout was a test-fixture deadlock, not a product Netlink defect.
  The observer now signals at the simulated start boundary, models the stopped
  old job, and handles a second scoped restart for ConnectAll zone promotion.
  Only `serve_startup_order_test.go` changed for this correction; product source
  and the installed package were not rebuilt by these Go tests.
- This Go rerun closes the previously failing source-test lane; it is not a new
  installed-Core or G6-G8 acceptance run. The separate VM Qt 6.10.2 CTest matrix
  already passed 12/12 on 2026-12-03 with the project pin left at 6.8.3. Exact-
  candidate UI and installed GNOME/Wayland acceptance remain open downstream.
- A non-release single-role issue #31 run exercised installed
  `1.4.0+diag.20261206.9` with live Core and Leshy. The harness source snapshot
  was `ec328…` (the package build info instead reports `f514…`), and the tracked
  harness SHA-256 was
  `35d6afe662f14a096659d5bb75fa99254cf71994875a66a3cbb059bb9dd0464b`; run exit
  was 0. G0/G1, G3/G3b, G4, G5, G6 and G7 passed; G2 and G8 were explicitly
  skipped. The G2 skip means this is not release acceptance; G8 was logged under
  the now-deferred external-handoff scope. G6 kept Leshy `NRestarts=0`; G7
  restored its DNS fixture. Output is
  `/var/tmp/kikimora-r8b-vm-disconnect-ec328-20261207-run2`.
- Post-run, `kk status` reported Core/aggregate and `fra-amnwg` Ready; Core,
  Leshy and the DNS owner were active with `NRestarts=0`, and the restart marker
  was absent. Root had approximately 298 MB free (99% used).
- A read-only live check at 05:00 UTC found package `1.4.0+diag.20261206.9`,
  Core/aggregate and `fra-amnwg` Ready, and Core/Leshy/DNS owner services active.
  However, `resolvectl dns` showed `192.168.1.1 fe80::1` on `enp0s3`, no DNS
  server on `kk-fra-amnwg`, and `resolvectl domain` showed no routing domains.
  No Go, CTest or acceptance process was running. Root still had about 298 MB
  free (99% used). The live system resolver is not currently shown as attached
  to Leshy; the earlier G7 PASS only proves its recorded temporary TCP-DNS test
  path, not persistent current system-DNS integration.
- A reversible DNS round trip on diagnostic `.9` then confirmed the feature:
  baseline mode was disabled; `kk dns enable` assigned `leshy-dns0` with DNS
  server `127.0.0.1:53053` and default domain `~.`. `resolvectl query
  chatgpt.com` succeeded, HTTPS returned 200, and `ip route get` selected
  `kk-fra-amnwg` with source `10.8.1.4`. `kk dns disable` restored the original
  disabled mode and router DNS. This resolves the apparent discrepancy but
  still needs repetition on the exact candidate.
- Removed three identified old generated build artifacts from VM `/var/tmp`:
  extracted diagnostic `1.4.0+diag.20261206.1`, the old `1.4.0` startupfix-v3
  `.deb`/tarball, and the 2026-12-06 G4 test binaries. The source snapshots were
  kept. Free space rose by 112,771,072 bytes to 411,021,312 bytes (98% used);
  the installed `.9` package and Ready service/role state were unchanged.
  Another old test directory contains a VPN profile and pre-test backups and was
  preserved.
- `harr git ls-remote --tags origin '*1.5.0*'` returned no matching tag. The
  GitHub Releases page could not be verified through the available web reader,
  so no downloadable 1.5.0 candidate has been confirmed; the clean-source build
  path remains necessary unless the user supplies a candidate asset.
- `go clean -cache` cleared the VM's 732 MB generated Go build cache; available
  root space then rose to 1,177,927,680 bytes (93% used). The cache is now
  effectively empty (12 KB); no candidate build has started.

1. **Keep the selected-route restart rebind as a release invariant.** Asa's chosen
   contract is one durable `restore_committed_owner` recovery with distinct
   schema-6 `RestoreIdentity` and `RestoreToadGeneration` fields; keep source-only
   `TargetIdentity` zero. Preserve the old checkpoint identity and exact park.
   Before mutation prove the same committed owner, enabled durable desired state,
   no pending stop, matching activation/mode generation, and the new Toad
   runtime/publication/ifindex. A fresh kernel snapshot must show the old selected
   row absent and exactly the park owned by the checkpoint or journal. Bind the
   one-shot route-write permit to journal revision and current `ToadGeneration`.
   Read back the exact new route, persist its `Owned` identity, prove lookup selects
   it, remove only the exact park through the protected path, verify, then finalize
   the journal and open admission. Legacy journals without restore identity keep
   their exact old-identity behavior; older binaries must reject schema 6 before
   mutation. Add failure-injection coverage for each durable boundary. Any stale
   generation, revision, foreign/missing park, or TUN recreation keeps the fence.
2. **Revalidate G6 on the exact release source.** The tracked single-role G6
   passed on diagnostic `.9` after the ordinary startup restore fix. Preserve
   the real Leshy systemd dependency, exact route/checkpoint/kernel identity,
   zero Core/Leshy restart-count increase, and 180-second contract. Keep the
   45-second Leshy gate and 90-second unit timeout unchanged. Diagnostic runs
   must restore the original restart policy; packaged acceptance must verify the
   configured Core start limit and record every Core invocation.

   The VM's baseline DNS mode was disabled, so `resolvectl` showed router DNS
   on `enp0s3` and none on `kk-fra-amnwg`. A reversible enable/disable round
   trip on diagnostic `.9` assigned `leshy-dns0` at `127.0.0.1:53053`; system
   `resolvectl` resolved `chatgpt.com`, HTTPS returned 200, and the route used
   the AWG TUN (`10.8.1.4`). The original disabled mode was restored. The
   earlier G7 PASS separately records TCP DNS while upstream UDP/53 was
   blocked. Repeat both checks on the exact candidate, retaining the
   tunnel-bound DNS/HTTPS proof.
3. **Run R8B issue #31 acceptance over Kikimora-managed roles.** The single-role
   G6/G7 results are not release acceptance. The operator supplied an
   AnyConnect/OpenConnect profile for `ve.ad-tech.ru`; a local managed-role `oc`
   TOML and separate TOTP secret file are prepared under the git-excluded
   `.local-vm-fixtures/ve-ad-tech/`, but have not been uploaded or connected.
   The password is pending; do not upload the fixture or attempt an
   empty-password connection. After it is provided, upload it to the existing
   Ubuntu VM, verify coexistence with fra-amnwg, and run G2's sibling-isolation
   checks before changing its status. G2 is
   mandatory: disconnecting either managed role must leave its sibling Ready.
   External system-wide VPN handoff is outside current R8B and Ubuntu 1.5.0
   acceptance. Rerun G6/G7 on the exact source candidate and capture all route,
   checkpoint, DNS, egress and restart-count evidence.
4. **Finish the exact-head R8B matrix.** The previously recorded snapshot passed
   D1-D18 (19/19), the 27-case mode-transition matrix, G4 (7/7), the selected-
   routes netns test, packaged Core start-limit v6, full Go tests and `go vet`.
   Keep those results tied to snapshot `b5aa85de…`; they are not final release
   evidence because the worktree is dirty. Post-ConnectAll full Go tests, control
   race, vet, synthetic OpenConnect interop and Qt 6.10.2 UI checks also passed on
   the current dirty source tree; hashes and per-run limitations are in
   `docs/toad-steps/09g-execution-log.md`. Remaining acceptance includes G2
   sibling isolation with the real OpenConnect role, G6/G7 on the exact installed
   candidate, and any remaining failure/restart/leak rows required by the R8B
   matrix. The 2026-12-08 15:15 VM continuation adds passing focused process-exit
    underlay-replay/Disconnect regressions and full `internal/control` plus
    `internal/core` unit packages on an identified two-file dirty-snapshot overlay;
    it does not replace the exact full-source matrix. Capture kernel, registry,
    checkpoint, publication, DNS and egress evidence on the frozen candidate.
5. **R8C:** Complete the native PC8C/C8R phase matrix with exact source,
   harness, MSI, failpoint-core and pinned-Leshy identities.
6. **P1R2:** Rebuild and recheck integrated Linux/Windows artifacts and package
   install contracts.
7. **X1R2:** Run exact-combined-source local and hosted revalidation, including
   the repaired Windows validation harness and required CI gates.
8. **Native C8R:** Run after R8A, R8B, R8C, P1R2 and X1R2 pass on the same
   corrected source SHA.
9. **Ubuntu 1.5.0 candidate acceptance:** Freeze the exact candidate from
   GitHub or build a clean frozen source SHA on `.51`; the latest GitHub release
   is 1.4.0, and the diagnostic `.deb` from snapshot `b5aa85de…` is not a
   release candidate. Keep the installed `.12` package in place until an
   upgradeable package built through the supported version path is available.
   Check disk and remove only exact obsolete generated artifacts. On identical
   candidate bytes, run W6.6 install/upgrade and package-owned purge cleanup while
   preserving the real profile/operator data, then all 26 W6.7 installed
   GNOME/Wayland steps. Keep Qt pinned at 6.8.3; test with the operator-accepted
   VM Qt 6.10.2 and record that SDK risk.

    This closes Ubuntu VM acceptance only. Full 1.5.0 release closure also needs
   W6.8 Windows regressions, W6.9 operator-workstation canary and W6.10
   publication digest checks.

**Deferred future work — external VPN clients:** Current Kikimora acceptance
covers only roles managed by Kikimora; it does not start, configure, or hand off
to an external system-wide VPN client. Leshy currently receives publications
for Kikimora-managed roles. A future integration needs a new external-client role
type, explicit role configuration, and a defined publication/handoff contract
to Leshy. Track and design that feature separately; it is not an R8B, Ubuntu
1.5.0, or workstation-cutover blocker.

**Historical blockers snapshot (2026-12-07 12:12 UTC; superseded below):** G2 remains open pending a live
managed OpenConnect `oc` connection alongside `fra-amnwg` and sibling-isolation
proof. The fixture is prepared locally but not uploaded or tested on the VM.
Full Go tests and `internal/control -race` pass on the identified
`ec328…` snapshot with the test-only observer correction. Issue #31 G3–G7 also
passes on diagnostic `.9` in non-release single-role mode; G2 was skipped, so
that run is not release acceptance. G8 was recorded as skipped before its
external-client scope was deferred.
R8B still needs its exact-final-source fault/restart/leak matrices and exact
candidate reruns; the selected-route restore/rebind boundary proof remains an
explicit gate. Installed `.9` is built from `f514b29a…`; Go/race PASS is from
different `ec32887e…` source, so no equivalence claim is established. `.9` is
not a frozen release candidate and the dirty worktree has no frozen candidate
SHA. The packaged Core start limit still needs
five-failure and sixth-start validation. Reversible Leshy DNS switching and
HTTPS through the AWG TUN passed on diagnostic `.9`, then the original disabled
DNS mode was restored; repeat on the exact candidate.
R8C/P1R2/X1R2/native C8R and exact 1.5.0 W6.6/W6.7 remain downstream. The VM
has 1,177,927,680 bytes free (93% used) after removing identified old builds and
the generated Go cache;
remove only identified obsolete generated artifacts before candidate build. No
calendar finish date is supportable; revise the estimate after R8B passes on one
identified source/build.

**Current blockers (2026-12-08 UTC):** G2 remains open because the real
OpenConnect password is pending. The prepared profile was not uploaded or
connected; live managed-role coexistence and sibling-isolation checks remain
unrun. Synthetic OpenConnect interop passed both the Toad-only and Core-managed
paths on the later source snapshot, but that does not prove connectivity or
coexistence with the real provider.

The latest R8B source snapshot tested on the Ubuntu VM is the dirty archive
`/var/tmp/kikimora-r8b-scope-fixed-20261208.tar`, SHA-256
`a720a8957834460b66cdeba4704dc12894185310379ed30408c249092869f7e0`, based on
HEAD `188a86faeb8172da7b7e045dd0ffa413f745bfc8` and pinned Leshy
`b87fea8d0145f9c5261b9854f8af2ac659fc0695`. The mode-transition crash matrix
passed 27/27, managed dual-profile D1-D18 passed, all seven G4 actual-reboot
boundaries passed, and the packaged Core start-limit harness passed both rate-
limit cases. The Go suite, control race suite, vet, selected-route, orchestration,
focused netlink and required Desktop suites also passed on the recorded source
snapshot. Packaging tests passed as diagnostics. These results identify tested
dirty source bytes, not a clean Git commit or release candidate.

The required desktop suites passed 11/11 with zero mandatory skips.
ui-visual-state passed 11/11 as greymouse against the restored Qt 6.10.2
goldens. Full CTest as root was 11/12 because its screenshot path contained
/root/.config/autostart/kikimora.desktop while the greymouse golden contains
/home/greymouse/.config/autostart/kikimora.desktop. The earlier aggregate-state
assertion cascade followed a same-slot missing-golden QFAIL that suppressed
later event-loop processing; after splitting those rows, the VM user's
aggregate-state checks passed. Keep the Qt project pin at 6.8.3 and record the
accepted 6.10.2 SDK risk.

The VM readback after the earlier Leshy-failed state showed recovery. A full
Core snapshot found `route_authority_ready=false` with the rollback-proof error
`the default-route rollback is unproved: restore the Leshy reload: systemctl
restart leshy.service: signal: killed`. Before one controlled Core restart,
durable defaults were verified as direct, the absent Leshy bypass file meant
direct mode, the durable marker and Core mode generation both equaled 1, the
selected-route checkpoint had zero entries, and there were no transition
journals, selected routes, or parks. No VPN profile or route configuration was
changed. The restart restored route authority and both Core and Leshy became
active.

After recovery, `fra-amnwg` remained Recovering while awaiting an AWG2 handshake.
One managed retry made no progress; the role still had no received handshake.
A 40-second passive header-only capture on `enp0s3` observed 48 outbound UDP
packets to `72.56.119.116:31912`, zero inbound packets, and zero drops. No packet
payload was captured. This leaves the underlay/peer return path unresolved; it
does not prove that the remote server is down. The endpoint route remains via
the LAN gateway. Leshy system DNS is disabled, there is no active Leshy DNS
interface, and the system resolver still points to the router; no current
system-DNS-over-tunnel claim is supported. See the latest 2026-12-08 continuation
in `docs/toad-steps/09g-execution-log.md`.

The protected W6 backup at `/var/tmp/kikimora-w6-20261207` remains intact
(400 MiB); the last post-cleanup disk read showed 680 MiB free (96% used). The
canonical discovery helper still falls back to `.74`; use explicit
`--host 192.168.1.51` for this bridged VM.

R8B remains incomplete because live real-provider G2 coexistence and G6/G7 AWG
handshake plus tunnel-bound DNS/HTTPS proof are still open. The recorded dirty-
snapshot crash/reboot/start-limit matrices passed, but exact frozen-candidate
reruns remain open. No `1.5.0` tag was found, and the dirty worktree has no frozen
candidate SHA; W6.3 integrated release packaging and W6.4 candidate freeze are
therefore open. W6.7 also needs its missing 26-step AT-SPI journey implemented
before it can be exercised. W6.6 install/upgrade/purge and candidate W6.7 run
remain open until the exact candidate exists. R8C/P1R2/X1R2/native C8R, Windows
W6.8, workstation W6.9 and publication digest W6.10 remain downstream. Do not
claim Ubuntu production readiness or estimate a finish date until the remaining
acceptance gates pass on identified source and package bytes.

### 2026-12-08 08:42 UTC — current dirty-snapshot VM acceptance

- The tested source archive is SHA-256
  `858398f7cfaca016462b988fc8aeb47e07d393289a7cb0d808cf20d7daf3b11f`, based on
  Git HEAD `8eafdf42e4c911032c059f226eccb52c23177121` and pinned Leshy
  `b87fea8d0145f9c5261b9854f8af2ac659fc0695`. It represents the dirty host
  worktree, not a clean commit or release candidate.
- A read-only GitHub release lookup at 08:44 UTC still found 1.4.0 as the latest
  published release; `ls-remote` found no `1.5.0*` or `v1.5.0*` tag. There is no
  published 1.5.0 candidate to fetch.
- On this snapshot, the Ubuntu selected-route netns harness passed (harness SHA
  `a3b95faec04048d5f319f67c74ce230b9e924c8f0f0576776a144eab3f3817d6`). Managed
  dual-profile D1-D18 passed (harness SHA
  `cfd88b2582df7b5bef2dda9700c90074ed2e1fdf1070d86135d71ec86c0bc560`); the
  protected `/etc/kikimora/leshy` tree digest was identical before and after
  (`2359fe09eae2ffe87eb25eac4254d6a8bb6e8ca0cd3bf774a39432e7f2cf575e`). The
  mode-transition crash matrix passed 27/27 with zero failures (harness SHA
  `bb1f7adc299c46ee644b3234253e9575d56bad5a280c20c414306cc4ea149c2b`); the
  unrelated route/rule baseline was unchanged (`e71c06f2e43f586215f5209f27c550864e00ad1084ff90367f14d6d4838a1359`).
- The tracked G4 harness (SHA
  `36631809bc8d13c04c5d0d8bb87cbc22c3317a1380e7fba945e8436b6b30e755`) passed
  all seven actual VM reboot boundaries: prepared, config-written,
  marker-written, generation-committed, selected-active, park-applying and
  park-retiring. Every verify phase proved Core recovery before Leshy and the
  same route/rule snapshot. Per-case evidence remains at
  `/var/tmp/kikimora-r8b-g4-20261208-run2` (232 KiB). The first post-reboot
  verify attempt could not find its `/dev/shm` harness because reboot cleared
  tmpfs; the same archive was restored to `/var/tmp`, SHA-verified, and the
  saved case then passed. This was an evidence-transfer interruption, not a
  product failure.
- Full Go tests, `go vet`, the control race suite, required desktop suites and
  `ui-visual-state` also passed on this dirty snapshot. The Qt 6.10.2 VM run is
  under the accepted SDK-version risk; the project Qt pin remains 6.8.3. Service
  cutover and console release-packaging diagnostics passed. Integrated release
  packaging reached its provenance check but could not establish a clean source
  SHA from the deliberately git-free archive; that is not release acceptance.
- After all reboots, the installed package remains
  `1.4.0+diag.20261207.12`; Core, Leshy and the Leshy DNS integration unit are
  active, with no failed systemd units or test network namespaces. Core reports
  Ready, aggregate state Recovering, and `fra-amnwg` Recovering while awaiting an
  AWG2 handshake. `resolvectl` still points to `192.168.1.1` and `fe80::1` on
  `enp0s3`, with no DNS server on `kk-fra-amnwg`; the default route and lookup
  for `1.1.1.1` use the LAN router. This is not tunnel DNS or HTTPS egress proof.
- Removed the exact uploaded source archive, extracted source and test-binary
  directory after the run. The VM root now has 447 MiB free (97% used). No
  release package, VPN profile or protected `/etc/kikimora/leshy` data was
  replaced by this continuation.
- R8B remains open for real-provider G2 coexistence and AWG G6/G7 handshake plus
  tunnel-bound DNS/HTTPS. The OpenConnect password is still pending. There is no
  clean exact 1.5.0 candidate, so W6.6 install/upgrade/purge and the complete
  W6.7 installed 26-step GNOME/Wayland journey remain open. R8C/P1R2/X1R2/native
  C8R and downstream Windows/workstation/publication gates remain. Ubuntu
  production readiness is not confirmed.

Historical W0-W5 blocker inventory from 2026-11-27 (later W3-W5 closures above
supersede these rows):

~~~text
FIRST RUN / AUTH
    no complete fresh-desktop activation path;
    group-based socket authorization cannot become effective in the current
    GNOME session; ordinary logout may not refresh it with Linger=yes

ROLE CREATION / IMPORT
    missing explicit role name and lost current-profile context;
    duplicate Qt import parser rejects native AWG and drifts from canonical
    VLESS semantics; advertised OpenConnect URL path is incomplete;
    real CreateTunnel is disk-only/restart-required and uses the wrong state root

ROLE / PROFILE OPERATIONS
    duplicated/unwired role-detail paths, stale copied drawer snapshots,
    row-index mutation identity, incomplete CRUD and operation-scoped feedback;
    UI offers actions/default choices the core guarantees to reject

PROFILE / DEFAULT POLICY
    UI presents a per-profile default while the core stores one global owner;
    normal A->B switch with different defaults is a manual three-command flow

INSTALLED ACCEPTANCE
    U8e does not launch the installed /usr/bin/kikimora-ui and requires an
    already-Ready core; G5 manually starts the service. Their green union did
    not exercise the failed first-run desktop journey.
    Ownership (09G W0.1, 2026-11-27): guest-run-suites.sh is the
    installed-core Qt component suites lane — offscreen test binaries against
    the installed core socket. It does NOT satisfy installed-executable,
    graphical-session, first-run-authorization or XDG-autostart acceptance;
    those belong to the installed desktop journey (09G-W0.2,
    installed-desktop-journey-vm.sh) and to W6.7's real GNOME/Wayland
    operator journey.
~~~

The 2026-11-25 K1-K8/J/U/L evidence below is retained for traceability and to
show exactly what those gates covered. Where an old gate protects a real
fail-closed invariant it stays mandatory; 09f identifies which historical
GREENs protected incomplete desktop contracts and which additional journey
gates must be added.

Historical 2026-11-25/26 post-c709710 evidence recorded the chain
R8A → R8B → R8C → P1R2 → X1R2 → C8R is GREEN on one corrected source head:

~~~text
931faead28e74a7c5c04bd6880a326525f1c3278
fix(r8b): validate startup desired policy before the authority proof + all-off dormancy

R8-chain docs head:
b92412e (docs only; no source delta — git diff 931faea..b92412e = execution log)

release-candidate source head:
b386e71 (1.4.0 rebuilt r2 with the kk --help fix; final installed acceptance)

C8R re-anchor source head:
cd8631c for 1.3.1; the 1.4.0 rerun on baf40e3 / MSI 96a137e6 is GREEN (66/0)

Leshy companion pin:
61786d4 for the 931faea chain; v0.6.0 / b87fea8 now
~~~

That historical acceptance does not close the 2026-12-05 R8B continuation above.
Current authority:

~~~text
docs/toad-steps/08d1-post-c709710-pre-c8r-audit-2026-11-17.md
docs/toad-steps/08d1-execution-log.md  (R8A/R8B/R8C/P1R2/X1R2/C8R evidence entries)
~~~

Hosted combined-head evidence (X1R2):

~~~text
931faea exact source head — ALL FOUR workflows SUCCESS:
    Desktop UI      44567895517    SUCCESS   (windows/macos/ubuntu, real-core matrix green)
    Build packages  44567895571    SUCCESS   (deb+tar.gz, MSI+zip, packaging contract tests)
    Toad core       44567895643    SUCCESS
    ShellCheck      44567895757    SUCCESS

b92412e docs-only head (source-identical):
    ShellCheck      44569108003    SUCCESS
    Toad core       44569108005    SUCCESS
    (Build packages / Desktop UI are path-gated and do not trigger on docs;
     their 931faea runs above are the code-identical hosted evidence)

Local gates at 931faea:
    go test ./..., go test -race ./internal/control,
    go test -race ./cmd/kikimora-core, gofmt, vet, git diff --check   PASS

P1R2 integrated artifacts (built by hosted Build packages 44567895571 at 931faea):
    kikimora-1.3.1-windows-amd64.msi      f9b1dc0cb3b0c5b738e859104cdfcad18cebe4c4daccfcadbc6ca7e76a1ad601
    kikimora-1.3.1-windows-amd64.zip      031b4b2e24bae58ad771d5121f2d2bec811a04b330baf30d8ec89bf965392e7e
    kikimora_1.3.1_amd64.deb              56b0323802da8cd884ed44f719059d6a3c3acf4d863f81e4fac9fe0b4164ded2
    kikimora-1.3.1-linux-amd64.tar.gz     9b1701c99fc9f1d065a2a490b28ceb0505c74f41f97e65b41af9c6c63bfd9f3a

C8R native (win10 VM 192.168.3.93, 2026-11-19):
    harness: packaging/windows/test_state_layout_upgrade.ps1 sha256 6a2ae8d1447a2d704fe1c9b9809279f35d317561eff13f776d4d6745765fdab0
    candidate MSI   f9b1dc0cb3b0c5b738e859104cdfcad18cebe4c4daccfcadbc6ca7e76a1ad601 (the hosted P1R2 artifact)
    failpoint core  74e4760a840ef66fbcebd59052f18393539d010202635374cbb02a30936c0d41
                    (built on the VM from b92412e source, -tags kikimora_test_failpoints)
    leshy           6a7265c64c79aa8ab5ee76f9266fb77a842c1544ea9f3c4ccc32a8bda7aae075
                    (the candidate artifact's bundled pinned-companion build)
    RESULT: GREEN — PASS=66 FAIL=0, incl. legacy-local, legacy-managed,
    partial-destination, all four in-flight phase subrows
    (after_prepared / after_config_written / after_marker_written /
    after_generation_commit), restart subrows; read-only MSI database
    preflight before the first Reset-Machine
~~~

C8R re-anchor on the final head (win10 VM 192.168.1.246, 2026-11-24):

~~~text
harness          packaging/windows/test_state_layout_upgrade.ps1
                 sha256 6a2ae8d1447a2d704fe1c9b9809279f35d317561eff13f776d4d6745765fdab0
candidate MSI    ba7202b9aefc98950bff4e07260b9e6eda575be3f243b482fa22b46af653622e
                 (the hosted cd8631c artifact, version 1.3.1)
failpoint core   a3444bbccee3d0fcb42d4fb42f5d1c785a74c1b01e228598778f22c5955d2590
                 (built from the 461092d tree; the Go source is identical to cd8631c;
                 -tags kikimora_test_failpoints)
leshy            4428711c07704881ef256140ff907c56f4bf385ff8b48aa9dee855562a684526
                 (the cd8631c artifact's bundled 5e7d711 build)
RESULT: GREEN — PASS=66 FAIL=0, incl. legacy-local, legacy-managed,
        partial-destination, all four in-flight phase subrows and restarts
~~~

J1-J5 candidate (2026-11-24):

~~~text
Leshy tag          v0.6.0 -> b87fea8d0145f9c5261b9854f8af2ac659fc0695
Kikimora head      b386e71cfde2c35858a0d3e959dfe38749d958e7 (1.4.0 r2)
workflows          ShellCheck 45465423176, Desktop UI 45465423234,
                   Toad core 45465423450, Build packages 45465423068
deb                65904655fd8099bbb0dbc4abe31f9d40b17db5eed7f9cfdeaf00895d5363e079
tar.gz             9275ef2bf8cae9215cc9690a45ba2c974dd0fddfeb68685b593b924f0191b27e
MSI                8ae1022ed8d262ceaabc2f77e56f761e3be625fde61f9b56ae3cce361f56e653
portable zip       a449884a3d8a56aa52ee0f1118e654c7a728bb2c7e023dbe34855433573f882f
J5                 Linux fresh+reboot+verify GREEN; Windows FreshMsi +
                   managed smoke + reboot + post-verify GREEN
~~~

~~~text
R8A/R8B/R8B-2.8 native PROD4 (ubuntu2604 VM 192.168.3.74, 2026-11-19):
    managed-dual-profile-netns.sh --source-sha 931faea:
    rows D1-D18 19/19 PASS, RC=0; /etc/kikimora/leshy digest identical
~~~

Known non-blocking flake (watch item, twice observed on loaded windows
runners, 20/20 local windows runs pass):

~~~text
TestDuplicatePositiveSnapshotsCoalesceValidation "validation did not start"
    d0cac50 run 44157402491 and f86beb3 run 44558993245; both times the probe
    dial was healthy and the wait consumed exactly testWaitBudget.
~~~

Current execution cursor:

~~~text
G1-G6  GREEN  the Linux core vertical on the corrected head (2026-11-20;
               every stage natively on the ubuntu VM, see the execution
               log's G1-G6 entry)
H      GREEN  the Windows vertical re-anchored on the cd8631c MSI with the
               live VLESS endpoint: cutover 32/0, H2 16/0, H6 FreshMsi/
               FreshPortable/UpgradeLocal/Schema1Empty/Schema2 GREEN,
               UpgradeSchema1Ambiguous GREEN (the afterInstallFinalize
               schedule preserves the previous product across the abort);
               two product defects the round proved are fixed (install.ps1
               TOML unescape + the MajorUpgrade schedule, cd8631c)
I1-I3  GREEN  the v2-only managed compatibility cut (Leshy 5e7d711 +
               kikimora a4e6fd9 + the companion pin 773cdac); the Linux
               managed smoke full suite PASS, the stale v1 client fails
               closed, the CI smokes green after the enable-driven fix
U8e    GREEN  the installed-Linux desktop acceptance (8 suites, zero
               mandatory skips; pre-J installed-suite proof)
U9e    GREEN  the installed-Windows desktop acceptance (8 suites, zero
               mandatory skips; pre-J installed-suite proof)
I3-Win GREEN  the Windows managed smoke ran the bundled v2-only Leshy with
               zero capability mismatches in the H round
C8R    GREEN  re-anchored on the cd8631c MSI (PASS=66 FAIL=0, 2026-11-24;
               the evidence block above)
J1-J5  GREEN  Leshy v0.6.0 tag b87fea8, the tag/SHA pin, Kikimora
               1.4.0, all four candidate workflows on baf40e3 and the
               exact-artifact package smoke + reboot on both VMs.
C8R    GREEN  1.4.0 MSI 96a137e6 (pre-r2), PASS=66 FAIL=0
U8e    GREEN  final r2, deb 65904655, 123 passed / 0 failed / 0 skipped, RC=0
U9e    GREEN  final r2, MSI 8ae1022e, 123 passed / 0 failed / 0 skipped, RC=0
U12    GREEN  closure record in the UI docs and execution log
K1-K8  GREEN  operator-designated production host ubuntu2604
               (192.168.1.51): managed schema2 gen 3, selected routes via
               kk-xray0, HTTPS rc=0, disconnect/reconnect and core/Leshy
               restart recovery, 31/31 stable 5-minute samples, rollback
               and dead-man timer exercised. The host is a VirtualBox VM
               explicitly designated production-host by the operator;
               physical Wi-Fi/rfkill hardware is absent.
L1     GREEN  source frozen at b386e71 (docs only after); no tracked binaries
L2     GREEN  tag 1.4.0 -> b386e71 (r2)
L5     PRODUCTION PUBLISHED  GitHub release 1.4.0 (id 457286187):
               https://github.com/smollgreymouse/kikimora/releases/tag/1.4.0
               prerelease=false; operator-designated production host note.

FINAL ACCEPTANCE (2026-11-25): the operator designated ubuntu2604
(192.168.1.51) as the production host. K1-K8 re-ran on the r2 deb
65904655 with managed schema2, selected routes, HTTPS, restart recovery
and 31/31 stable samples. Release 457286187 is production
(prerelease=false); the kk --help banner is fixed and republished
(b386e71). The VM-host caveat (no physical Wi-Fi/rfkill hardware) is
recorded in the execution log.

FINAL PRODUCTION VERIFICATION (2026-11-25, independent re-check): release
457286187 is draft=false / prerelease=false with target b386e71 and shows
as "Latest"; the annotated tag 1.4.0 resolves to b386e71 both locally and
remotely (tag object 847917b); all six stored asset digests equal
SHA256SUMS / SHA256SUMS-windows; the deb and tar.gz re-downloaded from the
release carry help.sh blob c697f74 (the b386e71 source) and VERSION 1.4.0;
the installed package on ubuntu2604 is byte-identical to the published deb
and reports 1.4.0 in `kk --help` and `kk version` (core 1.4.0 real, Leshy
0.6.0); the host is back to the direct default route with no selected
routes and no dead-man timer. Evidence in the execution log's "FINAL
PRODUCTION VERIFICATION" entry.
~~~

CI flake census (the reruns all green, watch items): the linux-awg2-interop
reference-restart handshake race, two distinct Desktop UI macos-15
single-test failures, one Desktop UI windows role-Validating stall — every
rerun of every failed job returned GREEN on the identical code.

Deferred by operator decision (2026-11-19): R8A 1.6b — the extracted
commitProfilePolicyMutation executor. The audit marks it a style preference,
not a gate; the inline coverage works and passed the whole R8→C8R chain.
It stays deferred indefinitely and may be picked up someday as post-release
cleanup — NOT before G1-H6 close, because any source change re-heads the
exact accepted SHA and would force P1R2/X1R2/C8R re-runs for a zero-behavior
refactor of the most delicate transaction path.

Historical audit findings (all closed by the R8A-R8C chain above; retained
for traceability, not as current blockers):

Confirmed residual blockers include:

~~~text
R8A:
    exported disk-only Manager.SetRoutingList escape hatch
    standalone generate uses permissive bypass reader
    managed SetBypassMode can accept a zone-less role
    SetRoutingListLive accepts orphan/unknown role policy
    Leshy renderer derives zone identity from list filename instead of the loaded role's stable zone
    profile undo journal has no durable committed phase
    SetTunnelProfiles active-composition moves bypass the crash journal
    CreateTunnel in an existing managed activation is not added to marker authority
    RemoveTunnel can delete cleanup authority before a loaded role is safely retired

R8B:
    A->B handover has no target family/route preflight before first park
    protected owner->direct with an existing bypass prefix calls ApplyBypassToOwner("") and fails after policy commit
    a bypass.conf write failure after ParkAndWithdraw can clear the fence without restoring the source route
    ParkAndWithdrawBypass can fail after partial park/withdraw mutation and the caller still clears the fence
    failed runtime handover is not registered in bypassRecoveryOwners
    pending handover recovery is incorrectly coupled to source-role process liveness
    handover completion can clear an unrelated policy quarantine
    ReprovePolicyAuthority can clear quarantine while bypassTransition is still active
    policy quarantine is advisory only; the core still accepts new live mutations
    DisconnectRole can stop the current default-VPN owner
    SetBypassMode accepts an already undesired/stopped owner
    ConnectRole can enable a role outside the active profile
    DisconnectAll and graceful ReleaseProduct can leave synthetic bypass selected ownership live
    DisconnectAll leaves the generated Leshy catch-all bound to the stopped configured owner
    durable configured bypass and effective runtime bypass are not separated for all-off
    route authority can become Ready before persisted desired/default policy is validated
    all-off/missing desired must be valid effective-direct state, not a corrupt default-owner state
    Connect/Disconnect role/all desired-state mutations are not serialized with policyMu
    Desktop SetTunnelProfiles optimistically corrupts local membership on a core rejection;
      remove optimistic m_roleProfiles mutation and wait for authoritative success snapshot
    current Windows go-unit evidence is red but unclassifiable because
      TestDuplicatePositiveSnapshotsCoalesceValidation discards Server.Serve error/readiness

R8C:
    Go migration/schema1 compatibility fixes are retained
    native test_state_layout_upgrade.ps1 still lacks partial-destination plus
    prepared/marker-written/generation-committed rows
    the C8R harness still uses ErrorActionPreference=Continue
    C8R must separately prove legacy schema-1/2 managed role->zone bindings;
      parsing/recovering the marker alone cannot open route authority
~~~

R8A implementation contract and focused acceptance are owned by the
[post-c709710 audit handoff](docs/toad-steps/08d1-post-c709710-pre-c8r-audit-2026-11-17.md#6-2026-11-18-r8a-source-follow-up).
Implement the Asa decisions there as the stage plan:

- Use one durable schema-2 prepared/committed transaction for
  `CreateProfile`, `SetProfileRoles` and active `SetTunnelProfiles`; publish
  memory/epoch and schedule settlement only after the durable commit point.
  Keep schema-1 startup rollback compatibility and quarantine unresolved writes.
- For managed tunnel creation, durably stage the exact role/zone/activation
  identity for next startup. For removal, write a retirement tombstone, close
  admission, stop the role, prove owned routes/parks/checkpoints are gone, then
  reconcile desired state, TOML, marker and generated policy before success.
  Reject retirement while the role is configured bypass owner; require a
  separately confirmed policy switch first. Resume interrupted work by tombstone
  identity.
- Render and authorize from one validated `RoleZones` map. Use
  `EffectiveEndpointPolicy().Zone` as the Leshy zone and the role's publication
  path as its target. Validate the whole role map, reject unknown/orphan lists
  before any write/reload, and check every managed default-owner assignment
  independently of `managedSelectedRoles` membership.
- Remove `Manager.SetRoutingList`; make standalone generation use
  `ReadBypassModeStrict`. These are part of R8A, not cleanup after the larger
  changes.

R8A exit evidence must cover: custom-zone end-to-end route resolution;
duplicate/empty zones and zone-less default owners; unknown setter, stale
orphan startup/regeneration and strict generator failures before side effects;
profile journal crashes before/after commit, ambiguous marker writes, rollback,
cleanup and restart; active membership TOML+desired crashes; managed staged add
before/after restart; removal of a running/desired role with v4/v6 selected
routes and parks, bypass-owner rejection, foreign-row preservation and
retry/restart after every partial cleanup. Verify exact files, API result,
snapshot, authority gate and settlement at each injected failure. Do not mark
R8A complete from source edits alone.

The schema-1/2 managed role-to-zone binding migration is a separate C8R gate.
Automated conversion requires complete activation-owned evidence for every
pair; current TOML uniqueness, zone-set equality or a missing checkpoint are
not proof. Keep authority closed for incomplete/conflicting evidence and
require explicit reactivation only after old ownership is proven cleared.

Temporary audit-only Go tests used to reproduce these failures were removed.
The old post-X1 packet remains historical implementation evidence; the
post-c709710 packet owns all current continuation decisions.

The previous post-e7ec9c2 remediation remains useful and is retained below as
historical/implementation evidence:

~~~text
AUD1  COMPLETE  2748823 profile composition one durable policy transaction
AUD2  COMPLETE  a4b5ffe fail-closed live policy transactions (bypass/lists/IPv6)
AUD3  COMPLETE  8043e02 + dee4b0b publication generations + DNS-only D12/D13
AUD4  COMPLETE  f7c831b graceful vs transient restart (D16a/D16b) + teardown fix
AUD5  COMPLETE  7c9c720 Desktop full-snapshot resync algorithm

T1R   COMPLETE  f7c831b identity blocks, MSI/deb preflights, dns-dual-stub
                tests, --release contract, pinned acceptance-harness-contracts job
~~~

Native PROD4 acceptance evidence on the exact committed head (ubuntu2604,
pinned Leshy 61786d4, disposable fixture root, /etc digest unchanged):

~~~text
source sha f7c831bbb13d1efbee58a7356711f9e329069689
managed-dual-profile-netns.sh D1-D18: 19/19 PASS, RC=0
AUD3 exit: D12/D13 same-prefix DNS -> Leshy -> core proof, no restart
AUD4 exit: D16a graceful + D16b transient marker restart, no manual retry
~~~

Two product defects were found and fixed BY that acceptance (f7c831b):
ShutdownProduct reached ParkRegistered without FreezeSelected (every managed
role silently skipped parks+withdrawal on the transient path), and the Linux
v6 park projection rejected the kernel-managed dev lo on unreachable rows.

Historical pre-P1R log head: b4ebc5b on the f7c831b lineage.

Mandatory audit/implementation packet (superseded for live status by this
block; the packet's stage definitions remain authoritative for detail):

~~~text
docs/toad-steps/08d1-post-e7ec9c2-t1-audit-2026-11-16.md
~~~

Previous P1R/X1 evidence (retained, but superseded for the next native run
once PC8A-PC8C change source):

~~~text
P1R  COMPLETE on 85db60d:
      Build packages 43945842968 GREEN

X1   COMPLETE on 85db60d:
      Toad core    43945843006 GREEN
      Desktop UI   43945842976 GREEN
      ShellCheck   43945843086 GREEN

This evidence proves the pre-audit head. It does NOT authorize C8R after the
new product/harness fixes. P1R2/X1R2 must re-establish one exact corrected SHA.
~~~

Status of the executor's prior work:

~~~text
PROD1/PROD2      COMPLETE as corrected by AUD1/AUD2
PROD3            IMPLEMENTATION RETAINED; C8R native acceptance still required
PROD4            COMPLETE (native D1-D18 evidence above)
PROD5            IMPLEMENTATION RETAINED
UIR1             COMPLETE (Desktop UI all-OS green incl. Windows resync)
UIR2-UIR5        IMPLEMENTATION RETAINED (U10 pinned goldens green)
P1               COMPLETE as rerun (P1R 43945842968)
T1               SUPERSEDED BY T1R (expanded inventory frozen in f7c831b)
~~~

Historical X1 local gates on the accepted 85db60d product lineage were green: go test ./..., go test -race ./..., gofmt, vet, git diff --check and Desktop Layer A suites. PC8 fixes require X1R2.

The product release goal remains explicit: an installed build must prove
**two VPN roles active simultaneously**, independent selected routing through
both, safe default/bypass routing, atomic/latest-intent profiles and membership
edits, correct Leshy invalidation on leave/rejoin, graceful/transient restart
semantics, and all supported Desktop mutations against the real core.

Lab VM access remains infrastructure, not a discovery task:

~~~text
scripts/lab/vm.py
docs/lab-vms.md
AGENTS.md
~~~

This file is the single execution-order authority for current core + Leshy +
Desktop + packaging + VM acceptance.

## Historical evidence update — 2026-11-12

> Superseded for current continuation by the 2026-11-16 audit above. Keep this
> section only as historical evidence of how the earlier roadmap was formed.

The source identity and CI snapshot in §1 below records the planning baseline
at consolidation time (`b751134`), not the current source. Its old failed-run
facts are historical. The current source/CI audit is
[08D1 current-state audit — 2026-11-12](toad-steps/08d1-current-state-audit-2026-11-12.md),
which records exact-head `8937ce7bca084d069013e7d8e3bb526d27764ab4` and the
four successful workflow runs. This update does not accept Phase E Windows,
Phase F, or Phase G and does not change the ordered gates below.

The Windows Desktop UI job is green at the workflow level but its nine suite
logs are empty and the required-suite wrapper accepts that condition. Treat
Desktop UI release acceptance as BLOCKED until the runner requires valid
QtTest totals and positive counts, then rerun and independently inspect the
fixed-head artifacts. This is a separate desktop evidence gate, not a change
to core R7 or the planned Phase G VM scope.

Core CI is green for the hosted R7 scope, but its focused barrier command omits
the tagged-only `TestRecoveryWithdrawSelectedMarkerOrdering` case. R2/R7
coverage remains incomplete until that exact test is selected and passes on a
fixed exact head; see the audit addendum for the R3/R5 source-test follow-ups.

It consolidates:

- the current 08D1 core/managed-routing audit and remediation;
- the production-readiness core phases and their VM/package gates;
- the Desktop UI/UI↔core audit;
- the Desktop UI executor/test coverage packet;
- the Phase G investigation recorded after 739e1ab;
- the current real Windows core/Leshy implementation reality.

An executor must not choose an alternative architecture or reorder stages.
Where an older document conflicts with this roadmap, this roadmap wins on
status, platform scope and execution order. The referenced subordinate packet
wins on implementation detail only where this roadmap explicitly delegates to
it.

---

# 1. Historical consolidation baseline — superseded for current status

> This section records the 2026-11-11 planning baseline. Do not use its
> `origin/master`, core/desktop status or CI values as the current handoff.
> Current status and entry point are the 2026-11-16 block at the top of this
> roadmap and the linked production-readiness audit.

Planning source at the start of this consolidation:

~~~text
origin/master:
    b751134879a72f65fded8ad68fbb391e374d0a17
    docs(08d1): Phase G start — VM preparation, G1 blocking investigation

last core/test implementation change:
    739e1ab3cb9cab359e32ba036057616ce7f10910
    feat(08d1): Phase F — deterministic integration infrastructure

last desktop implementation change:
    a2bc44102e93ca53e3d1733e991a2bc1b11d37c5
    feat(desktop): per-role IPv6 toggle on the role drawer

local audit/remediation planning already rebased above origin/master:
    2de8f98 docs(08d1): add post-audit remediation plan
    08bf120 docs(08d1): fold phase-g investigation into remediation

pinned managed-routing Leshy companion:
    b87fea8d0145f9c5261b9854f8af2ac659fc0695
~~~

Core status:

~~~text
Phase A: accepted
Phase B: accepted
Phase C: accepted
Phase D: accepted
Phase E Linux: accepted
Phase E Windows clean/fresh install: accepted evidence retained
Phase E Windows upgrade path: REOPENED
Phase F: REJECTED / REOPENED
Phase G: BLOCKED
Phase H: BLOCKED
Phase I-L: BLOCKED
~~~

Desktop status:

~~~text
two-page Home + Settings product structure: RETAIN
Desktop production source since a2bc441: unchanged
RealCoreClient current-core mapping: incomplete
managed routing safety presentation: incomplete
mandatory live UI↔core tests: not reliable
Desktop UI workflow: not a release gate
Ubuntu installed UI gate: not implemented as a hard gate
Windows installed UI gate: existing runner is not a hard gate
UI release acceptance: BLOCKED
~~~

The b751134 Phase-G attempt against 739e1ab is exploratory evidence only.
It does not satisfy any G-stage exit gate.

Actual CI evidence for 739e1ab:

~~~text
Build packages 43016857864: SUCCESS
ShellCheck     43016857909: SUCCESS
Toad core      43016857823: FAILURE
~~~

Documentation-only b751134 confirms the same failure state:

~~~text
ShellCheck 43024324194: SUCCESS
Toad core  43024324300: FAILURE
~~~

All three go-unit jobs in 43024324300 fail at formatting before Vet/Build/Unit/Race.

---

# 2. Authority hierarchy

Read and execute in this order.

## 2.1 Master order/status authority

~~~text
docs/roadmap.md
~~~

This file decides:

- current state;
- release/platform scope;
- stage ordering;
- which older statements are stale;
- cross-core/UI dependencies;
- final release gate.

## 2.2 Core remediation implementation authority

~~~text
docs/toad-steps/08d1-post-739e1ab-audit-remediation.md
~~~

Mandatory for R1-R8 and the corrected G1 contract.

## 2.3 Core production/VM/release behavior authority

~~~text
docs/toad-steps/08d1-production-readiness-plan.md
docs/toad-steps/08d1-managed-selected-routes-completion.md
docs/toad-steps/08d1-post-d7-audit-and-continuation.md
~~~

Use these for detailed managed-routing invariants, G/H/I/J/K/L behavior and
regression matrices, subject to the exact execution-order and harness
supplements in this roadmap.

## 2.4 UI audit and implementation authority

~~~text
docs/desktop-ui-core-audit-2026-11-10.md
docs/desktop-ui-executor-coverage-plan-2026-11-11.md
docs/desktop-ui-test-execution-and-coverage-plan.md
~~~

The 2026-11-11 executor packet remains the detailed UI implementation packet.
The supplements in this roadmap are mandatory where that packet left an
implementation choice.

## 2.5 Evidence only

~~~text
docs/toad-steps/08d1-execution-log.md
docs/ui-coverage-matrix.md
~~~

Execution logs never override a red current test or a newer audit.
The 2026-11-12 audit addendum supplies the current workflow and source evidence;
it does not substitute hosted CI for a native or VM acceptance row.

Historical architecture/implementation documents remain useful background but
are not execution-order authorities:

~~~text
docs/desktop-ui-architecture.md
docs/desktop-ui-implementation-plan.md
docs/go-core-ui-toads-integration-plan.md
docs/toad-roadmap.md
docs/toad-steps/09-desktop-ui.md
~~~

---

# 3. Current platform truth

Old roadmap statements saying Windows is FakeCore-only are obsolete.

The current platform contract is:

~~~text
Linux
    real kikimora-core
    real Toads
    real Leshy
    real Qt/QML UI
    full managed-routing release gate

Windows
    real KikimoraCore Windows service
    real Toads / native route writer
    real Leshy Windows integration
    real AF_UNIX core control socket
    real Qt/QML UI
    full managed-routing release gate

macOS
    shared Qt/QML UI
    darwin core/toad builds
    macOS staging/package sources exist
    hermetic desktop/API CI remains mandatory
    native managed-routing vertical acceptance is NOT part of the current
    08D1 Linux+Windows release acceptance packet

FakeCore
    explicit --fake developer/test backend only
    never the automatic Windows production backend
~~~

Current 08D1 release scope is Linux + Windows native managed routing.
Do not claim native macOS managed-routing release acceptance from build-only or
desktop-hermetic evidence. A later native macOS vertical must be a separately
versioned packet before macOS managed networking is advertised as accepted.

Desktop CI still builds/tests the shared frontend on Linux/macOS/Windows.

---

# 4. Product and architecture invariants

These rules are fixed for all subsequent stages.

## 4.1 One network authority

~~~text
QML
    -> CoreBackend
    -> RealCoreClient
    -> versioned local control API
    -> kikimora-core
    -> Toad / route / Leshy ownership
~~~

QML never:

- shells out;
- parses human CLI output;
- writes routes/interfaces;
- independently decides network truth;
- bypasses the core's available_actions for role action eligibility.

## 4.2 One dominant UI structure

Retain exactly two top-level pages:

~~~text
Home
Settings
~~~

Profiles, role configuration, routing-list editing and role details remain
drawers/panels within that two-page product. Do not restore the historical
five-tab UI to satisfy stale tests or docs.

## 4.3 Managed-routing safety truth

A managed system is never presented as protected when:

~~~text
managed_mode == true
&& route_authority_ready == false
~~~

Mode transition, API incompatibility and reconnect-before-authoritative-snapshot
must all make additive/network mutations unavailable.

## 4.4 Family truth remains independent

IPv4 Ready does not imply IPv6 Ready and vice versa.

The UI consumes:

~~~text
roles[].families.ipv4
roles[].families.ipv6
~~~

and never reconstructs them from route_ready.

## 4.5 One writer and exact ownership

All core routing tests preserve the existing 08D1 invariants:

- exact selected-route identity;
- exact park identity;
- no prefix-wide ownership inference;
- no local fallback during managed authority loss;
- no local + managed writer overlap;
- checkpoint/fence/generation semantics stay fail-closed.

## 4.6 Tests are part of the product contract

A stage is not green when:

- a mandatory QtTest case QSKIPs;
- a mandatory Go test was skipped by an earlier formatting failure;
- an unexpected QML warning is merely logged;
- a VM runner prints a failure but exits zero;
- an ad-hoc /tmp script substitutes for a required versioned harness;
- a test touches product /etc, /var/lib, /run or ProgramData when it claims to
  be hermetic Layer C.

## 4.7 Audit-finding ownership index

Every release-relevant finding from the two current audits has one owning
stage. Do not close a finding from a different stage merely because a nearby
test is green.

Core audit:

| Finding | Owning stage |
|---|---|
| A1 Windows state -> state\\core without migration | C1 |
| A2 recursive tagged recovery barrier | C2 |
| A3 recovery barrier before, not after, RecoveryStep | C2 |
| A4 TestTriggerManagedRecovery no-op | C3 |
| A5 Ready-Toad unit suite red | C4 |
| A6 Ready-Toad lifecycle contract incomplete | C4 |
| A7 shared DNS QTYPE parser broken | C5 |
| A8 shared DNS helpers not actually shared | C5 |
| A9 Windows Row G bypasses SetRoutingList API | C6 |
| A10 Phase-F CI jobs missing | C7 |
| A11 exact-head Toad core CI red | C7 -> C8 -> X1 |

Desktop/UI↔core audit:

| Finding | Owning stage |
|---|---|
| P0-UI1 route-authority safety ignored | U1 + U3 + U8e/U9e |
| P0-UI2 independent IPv4/IPv6 readiness ignored | U1 + U3 |
| P0-UI3 selected-route diagnostics dropped | U1 + U3 |
| P0-UI4 ordinary CTest omits live UI↔core coverage | U5 + U6 + U7 |
| P0-UI5 live suites stale/red when actually run | U4 + U5 + U6 |
| P0-UI6 core API changes do not trigger Desktop UI CI | U7 |
| P0-UI7 no current exact-master Desktop UI evidence | U7 + X1 + U12 |
| P0-UI8 Windows guest runner can hide overall failure | U9i + U9e |
| P1-UI1 leshyIpv6 lost by RoleListModel::get | U1 |
| P1-UI2 FakeCore diagnostics schema differs from real core | U2 |
| P1-UI3 FakeCore Windows Leshy support stale | U2 |
| P1-UI4 RealCoreClient uses API v2 / weak Handshake | U1 |
| P1-UI5 command error lifetime stale | U1 |
| P1-UI6 reconnect command gating incomplete | U1 + U3 |
| P1-UI7 live tests do not reproduce production QML context | U4 |
| P1-UI8 QML warnings do not fail tests | U4 + U6 |
| P1-UI9 routing-list live test is not hermetic | U5 |
| P1-UI10 live core fixture leaks into product defaults | U5 |

The audit's previously-unproved functional list is also owned explicitly:

~~~text
authority/mode/family/selected diagnostics -> U1/U3
mode generation + redacted fingerprints -> U1/U3
managed_interfaces shape -> U1/U2/U3
IPv6 toggle reflects leshy_ipv6 -> U1/U3
autostart/show/hide/close-to-tray -> U3 + U8e/U9e
clipboard paste/import -> U3 + Layer-B test
diagnostics capture through real core -> U5
API incompatibility -> U1/U3
command error clear/recovery -> U1
real reconnect -> U5
keyboard/focus/high-DPI/visual safety -> U10
~~~


### 4.7.1 2026-11-16 production-readiness findings

These findings override the earlier assumption that the next unfinished work is
only U11:

| Finding | Severity | Owning stage |
|---|---|---|
| rapid A→B→A profile switch can leave `desired_enabled=true` with no process | P0 confirmed | PROD1 |
| active-profile membership edits do not reconcile desired/process state | P0 confirmed | PROD1 |
| multi-role SetProfileRoles can leave partially rewritten disk membership on mid-write failure | P1 durability | PROD1 |
| synthetic managed Leshy zone `bypass` has no selected-route role mapping | P0 confirmed | PROD2 |
| global bypass role may be disabled by the target active profile | P0 safety gap | PROD2 |
| Windows `config_written` transition cannot converge across `state -> state/core` migration | P0 release blocker / C8 | PROD3 |
| no current product-level real-core + Leshy proof of two VPN roles + profiles + bypass together | P0 evidence gap | PROD4 |
| real-core Desktop matrix omits several exposed mutations and rapid profile switching | P1 | PROD5 |
| current Desktop UI workflow 43821956899 is red on Linux/macOS/Windows | P0 CI | UIR1 |
| `run-required-suites.sh` lost executable mode and fails Linux/macOS CI before suites | P0 CI harness | UIR1 |
| Windows autostart test assumes Unix XDG file semantics | P1 cross-platform test defect | UIR1 |
| `desktop/tests/guest-run-suites.sh` is absent | P0 installed-gate gap | UIR2 |
| Windows installed runner still continues after readiness/test failures | P0 installed-gate gap | UIR3 |
| U11 current exact-head per-file coverage is red | P1 | UIR4 |
| U10 goldens exist only for local Qt 6.9.2, not pinned CI Qt 6.8.3 | P1 evidence gap | UIR5 |
| root README still describes the old Linux/shell product and old Leshy source | P1 release-doc drift | L pre-publish docs gate |

Implementation details and exact code entry points for the first 2026-11-16
audit are in
`docs/toad-steps/08d1-prod-readiness-audit-2026-11-16.md`.

### 4.7.2 Post-e7ec9c2 audit findings — current ownership

The newer audit supersedes the old "T1 next" cursor:

| Finding | Severity | Owning stage |
|---|---|---|
| SetTunnelProfiles commits TOML/memory before desired-state durability; failure leaves split truth | P0 confirmed | AUD1 |
| SetProfileRoles has the same post-TOML desired-persistence split | P0 confirmed | AUD1 |
| failed CreateProfile can leave a ghost declared profile in profiles.list/profileToRoles | P0 confirmed | AUD1 |
| bypass one->two allows concurrent Ensure to re-add old owner between Flush and commit | P0 confirmed | AUD2 |
| SetRoutingList reports OK and leaves new policy after Leshy reload failure | P0 confirmed | AUD2 |
| SetRoleIPv6 changes persisted/generated policy but never reloads running Leshy | P0 confirmed | AUD2 |
| live policy writers can race on one generated Leshy config without a shared policy lock | P0 architecture | AUD2 |
| RegenerateLeshyConfigForMode temporarily mutates live Manager mode fields while rendering target bytes | P1 concurrency/design | AUD2 |
| managed withdrawal clears publication zone/generation, so pinned Leshy can retain a stale Verified key | P0 confirmed cross-repo | AUD3 |
| PROD4 D12/D13 accept direct routeprobe fallback instead of DNS->Leshy->core re-Ensure | P0 acceptance defect | AUD3 |
| PROD4 harness rewrites /etc/kikimora/leshy config/lists/bypass instead of U5 runtime paths | P0 fixture isolation | AUD3/T1R |
| PROD4 D16 does not create restart marker, so it tests graceful release while claiming transient restore | P0 harness semantics | AUD4 |
| Desktop run 43881525349 is red on Windows stale-resync ordering | P0 all-OS gate | AUD5 |
| old T1 inventory omits PROD4 dual-profile and installed restart/teardown harnesses | P0 freeze gap | T1R |
| managed-dual-profile harness is not clean under the explicit T1 shellcheck invocation | P1 harness | T1R |
| Windows test_managed_reboot still lacks binary/source identity block | P1 evidence | T1R |
| Linux/Windows package lifecycle can mutate/uninstall before read-only candidate validation | P0 destructive harness | T1R |
| package lifecycle "restore baseline" does not restore exact prior package/state and Windows has no equivalent restore | P0 acceptance ownership | T1R |
| dual-profile DNS fixture has no semantic unit test, only syntax coverage | P1 harness contract | T1R |
| T1R static contract is not yet a dedicated hosted CI job; repo-wide ShellCheck can disagree with the explicit T1 invocation | P1 freeze reproducibility | T1R |
| active profile can become empty and drop its non-direct bypass owner because the invariant skips len(wanted)==0 | P0 confirmed | PC8A |
| unreadable existing routing/IPv6 policy is classified as absent and can be deleted by rollback | P0 confirmed | PC8A |
| corrupt bypass/IPv6/Leshy source policy silently falls back to direct/default truth | P0 fail-open | PC8A |
| authoritative bypass/routing/profile/desired writers do not all use fsutil durable replace; multi-file ProfileCompositionTxn has no crash-recovery journal | P0 crash consistency | PC8A |
| custom non-primary role can be selected as default VPN with empty leshy_zone but cannot be authorized by the managed marker | P1 upgrade/manual-config trap | PC8A |
| profiles.list silently drops invalid/duplicate persisted profile names instead of failing startup | P1 startup-truth gap | PC8A |
| CreateTunnel/RemoveTunnel still bypass the shared durable fsutil primitive | P1 persisted feature durability | PC8A |
| default-VPN A->B deletes already-resolved catch-all routes and requires another DNS Ensure before B owns them | P0 traffic-leak window | PC8B |
| a valid current-owner checkpoint containing Zone=bypass is rejected by startup checkpoint validation | P0 confirmed restart blocker | PC8B |
| routing-list/IPv6/bypass rollback can itself fail while route_authority_ready stays true | P0 policy quarantine gap | PC8A/PC8B |
| bypass destructive failure can clear the fence without restoring old selected/Leshy state | P0 confirmed | PC8B |
| Windows migration source-absent + destination-present branch is unreachable | P0 C8R blocker | PC8C |
| legacy schema-1 transition upgrader rejects valid prepared journals and can skip config proof when written-phase config is missing | P0 C8R compatibility blocker | PC8C |
| C8R state-layout harness lacks source/harness provenance and mutates before MSI semantic preflight | P1 acceptance evidence | PC8C |
| several frozen G/H/C8 harnesses still lack the source+harness identity required by T1R | P1 freeze gap | T1R2 |

Current residual architecture and exact code/test points:

~~~text
docs/toad-steps/08d1-post-c709710-pre-c8r-audit-2026-11-17.md
~~~

Implemented post-X1 baseline and historical code/test points:

~~~text
docs/toad-steps/08d1-post-x1-pre-c8r-audit-2026-11-17.md
~~~

Historical post-e7ec9c2 architecture and exact code/test points:

~~~text
docs/toad-steps/08d1-post-e7ec9c2-t1-audit-2026-11-16.md
~~~

---

# 5. Unified execution order

The original C/U/P ordering below was correct for the 2026-11-11 audit, but
the 2026-11-16 audit found new defects in code that had already passed those
implementation stages. Current execution therefore resumes with this **recovery
order**, which is authoritative:

~~~text
POST-c709710 RESIDUAL PRE-C8R REPAIR — CURRENT ENTRY
R8A    residual live-policy/profile/tunnel-lifecycle repair
R8B    residual default-route handover + desired/profile-state serialization repair
R8C    complete native C8R state-layout/legacy-transition matrix

ACCEPTANCE FREEZE / ARTIFACT REVALIDATION
P1R2   rebuild/recheck integrated Linux/Windows artifacts
X1R2   exact combined-head Go/Desktop/package/harness revalidation

WINDOWS UPGRADE ACCEPTANCE
C8R    legacy-local + legacy-managed + partial-destination + legacy in-flight phase matrix

CORE VERTICAL ACCEPTANCE
G1     standalone local Leshy on the exact combined head
G2     managed Linux success E2E INCLUDING dual-VPN/profile/default-owner handover
G3     Linux transition crash matrix
G4     Linux reboot matrix
G5     Linux package fresh install
G6     Linux package upgrade
H1     Windows local-writer/native identity
H2     Windows managed success + dual-profile/default-owner handover
H3     Windows transition crash + reboot
H4     Windows SCM dependency/readiness
H5     Windows auth/ACL
H6     Windows package fresh install + upgrade

FINAL MANAGED WIRE CUT
I1-I3  v2-only compatibility cut + Linux/Windows managed smokes

CANDIDATE / INSTALLED DESKTOP
J1-J5  immutable Kikimora + Leshy candidate artifacts
U8e    installed Ubuntu UI acceptance
U9e    installed Windows UI acceptance
U12    UI evidence closure

REAL HOST / RELEASE
K1-K8  Linux workstation canary
L1-L5  source freeze, tag, docs, artifacts, publish
~~~

Previously completed C1-C7, AUD1-AUD5, PROD1-PROD5, U1-U11,
PC8A-PC8C and T1R2 work are retained. R8A-R8C are narrow residual repairs:
they must not discard strict policy caches, durable fsutil writes, profile
settlement semantics, protected handover/checkpoint recovery, semantic
transition digests, source/harness identity, publication-generation
invalidation, Desktop resync, coverage or pinned goldens already landed.

R8B now also owns the explicit all-off/clean-stop invariant. Durable bypass.conf
is operator configuration, while the effective runtime bypass mode is direct
whenever every role is off. DisconnectAll must reload Leshy without the
synthetic catch-all and drain all synthetic bypass registry/park/checkpoint/
kernel ownership without rewriting bypass.conf; ConnectAll restores the
configured owner only after desired intent commits. Graceful ReleaseProduct
must drain the same route ownership before exit, while transient
ShutdownProduct keeps its existing fail-closed restart semantics. Extend
linux/tests/toad/vm-disconnect-teardown-acceptance.sh G3/G4/G5 with a real
synthetic bypass prefix so native acceptance proves this contract.

The exact Desktop workflow on b4218d8 is green, but c709710 Desktop run 44149222543 finished red. Its Windows real-core matrix exposed a real client bug: SetTunnelProfiles mutates m_roleProfiles optimistically and a rejected core command has no rollback/resync, so displayed membership can diverge. Remove that optimistic authoritative-cache write in R8B and require Windows real-core matrix green in X1R2. The same run also had Ubuntu runner-loss and an unacquired macOS job, so hosted infrastructure must be rerun as well.

T1R2 source+harness identity is complete and retained. Existing P1R/X1 and the
b4218d8 green workflows and the partial c709710 hosted evidence are historical evidence only; R8 source/harness changes require P1R2/X1R2 on one exact corrected SHA.

C8 is not accepted until R8A-R8C, P1R2 and X1R2 are green and C8R then proves
the corrected state-root migration/legacy-transition matrix natively.

The historical stage definitions below remain detailed references; do not use
an older handoff to jump around the current order above.

Why U1-U7/P1/X1 are before G/H:

U5 changes kikimora-core's test/dev runtime-path plumbing. Production defaults
must remain unchanged, but the change still touches core startup/config paths.
P1 changes the package builders/contracts that G5/G6/H6 are supposed to
accept. X1 then proves the exact combined head before privileged deployment.

G/H must validate that combined exact head. Do not accept G/H first and then
alter runServe/Manager path wiring or release-package composition afterward.

---

# 6. M0 — baseline and document freeze

Before code changes:

~~~text
git status --short
git rev-parse HEAD
git rev-parse origin/master
cat .github/managed-routing-companion.env
~~~

Record exact values in the execution log.

Do not stage/remove the user's unrelated untracked files.

The current known unrelated local files are not roadmap inputs:

~~~text
.gigacode/
docs/vbox-guest-network-analysis.md
kikimora1.png
kikimora2.png
kikimora3.png
kikimora4.png
~~~

Canonical lab-VM transport for every later native gate:

~~~text
scripts/lab/vm.py
~~~

Use:

~~~text
python3 scripts/lab/vm.py discover ubuntu --source
python3 scripts/lab/vm.py discover windows --source
~~~

immediately before a native acceptance run. Address resolution, authentication
fallbacks and upload semantics are documented in `docs/lab-vms.md`.

Do not use ignored `tmp/vm_*.py` / `tmp/win_*.py` helpers as acceptance
contracts and do not hardcode historical `192.168.1.x` addresses.

M0 exit:

- this roadmap is the documented START HERE;
- older Windows-FakeCore-only plan text is explicitly marked superseded;
- execution log points back to this roadmap;
- the tracked lab helper self-test is green.

---

# 7. C1-C8 — core remediation and Phase F re-acceptance

Execute R1-R8 exactly from:

~~~text
docs/toad-steps/08d1-post-739e1ab-audit-remediation.md
~~~

No Phase G work while any R-stage is red.

## C1 / R1 — Windows state migration

Production files:

~~~text
toad/cmd/kikimora-core/service_windows.go
toad/cmd/kikimora-core/state_layout_windows.go        # add
packaging/windows/install.ps1
packaging/windows/test_state_layout_upgrade.ps1       # add
~~~

Keep new authoritative state root:

~~~text
C:\ProgramData\Kikimora\state\core
~~~

Copy-and-verify exactly the four legacy core-owned files defined by R1.
Do not move per-Toad selected-routes state or the parent writer lock.

Exit is not unit-only: native legacy-local + legacy-managed + in-flight
transition upgrade rows must pass.

## C2 / R2 — recovery barrier

Delete the incorrect control-layer recursive barrier.

Implement:

~~~text
toad/internal/core/recovery_barrier_default.go
toad/internal/core/recovery_barrier_testbuild.go
~~~

Call only after a successful RecoveryStep in Engine.Recover before the next
step advances.

## C3 / R3 — test trigger

The tagged API method:

~~~text
TestTriggerManagedRecovery
~~~

must enter the real:

~~~text
Manager.requestManagedSelectedRecovery
    -> production recovery worker
    -> Engine.Recover
    -> real RecoveryDriver
~~~

No common-build exported trigger variable.

## C4 / R4 — Ready-Toad

Ready-Toad must:

- load a valid normal role config;
- fail Start when the configured interface is initially absent;
- report SessionConnected while started;
- publish family-filtered addresses;
- resample ifindex/address state on Rebind and RestartTransport;
- use one injected resolver seam in unit tests;
- produce revision changes that Subscribe can actually observe.

## C5 / R5 — DNS fixture

One fixture identity:

~~~text
A    203.0.113.10
AAAA 2001:db8:dead::10
~~~

The existing 739e1ab value 2001:db8::10 is superseded.

Both denial and managed-success tests use:

~~~text
linux/tests/toad/fixtures/dns-stub.py
linux/tests/toad/fixtures/dnsq.py
~~~

## C6 / R6 — Windows Row G

No Add-Content mutation of the real routing list.

Use:

~~~text
routeprobe set-list
    -> SetRoutingList
    -> production control API
~~~

Restore original list content through the same API.

## C7 / R7 — CI

Exact-head required:

- gofmt clean;
- all-OS normal Go unit/race path;
- focused tagged Phase F tests;
- release absence;
- shared DNS self-test;
- old denial smoke;
- managed-success Linux CI;
- Windows cross/package contract.

## C8 / R8 — re-acceptance

Only after all R1-R8 gates are green append:

~~~text
Phase E Windows re-ACCEPTED (fresh + upgrade)
Phase F ACCEPTED
~~~

Do not carry forward the historical 739e1ab "Phase F COMMITTED" as acceptance.

---

# 8. U1 — current core truth in the desktop backend

Detailed packet:

~~~text
docs/desktop-ui-executor-coverage-plan-2026-11-11.md §4
~~~

Implementation points:

~~~text
desktop/src/core/CoreBackend.h
desktop/src/core/RealCoreClient.h
desktop/src/core/RealCoreClient.cpp
desktop/src/models/RoleListModel.h
desktop/src/models/RoleListModel.cpp
desktop/tests/RealCoreClientTest.cpp
desktop/tests/RoleListModelTest.cpp
~~~

Required protocol/snapshot properties remain those in the UI executor packet.

Add these exact UI policy properties as part of U1; this closes an ambiguity in
the older plan:

~~~text
safeToMutate: bool
safeToDisconnect: bool
diagnosticsAvailable: bool
diagnosticsMutable: bool
~~~

They belong to CoreBackend and both backend implementations.
QML does not reconstruct these booleans.

RealCoreClient state definitions:

~~~text
apiCompatible =
    compatible Handshake v3 accepted
    AND current socket connection still belongs to that handshake

commandChannelReady =
    apiCompatible
    AND authoritative Snapshot received on the current connection
    AND startup_ready == true
    AND mode_transition == "none"

safeToMutate =
    commandChannelReady
    AND (!managed_mode || route_authority_ready)

safeToDisconnect =
    commandChannelReady

diagnosticsAvailable =
    apiCompatible

diagnosticsMutable =
    apiCompatible
    AND startup_ready
    AND mode_transition == "none"
~~~

On socket disconnect:

~~~text
apiCompatible = false
commandChannelReady = false
safeToMutate = false
safeToDisconnect = false
diagnosticsAvailable = false
diagnosticsMutable = false
startupReady = false
routeAuthorityReady is not actionable stale truth
~~~

Do not keep a stale compatible-handshake flag through reconnect.

## 8.1 Backend-side command guard

Do not rely only on button.enabled.

RealCoreClient must reject programmatic calls by class before sendCommand.

Exact classes:

~~~text
safeToMutate:
    ConnectAll
    ConnectRole
    RetryRole
    ValidateRole
    RediscoverEndpoints
    SetActiveProfile
    CreateTunnel
    CreateProfile
    SetTunnelProfiles
    RemoveTunnel
    SetRoutingList
    SetBypassMode
    SetRoleIPv6

safeToDisconnect:
    DisconnectAll
    DisconnectRole

diagnosticsAvailable:
    GetDiagnosticsSnapshot
    GetRoutingLists

diagnosticsMutable:
    SetDiagnosticsCapture
~~~

importTunnel is a local parse followed by CreateTunnel, so the CreateTunnel
guard is authoritative.

nextDemoScenario is FakeCore-only and never maps to production IPC.

When a blocked mutating method is called programmatically:

- send no IPC request;
- set a command-scoped human-readable blocked reason;
- emit snapshotChanged once;
- do not alter optimistic profile/member state.

In particular, SetActiveProfile and SetTunnelProfiles must test the guard
before changing local optimistic caches.

## 8.2 Role action classification

roleActionByName maps exactly:

~~~text
connect    -> safeToMutate
disconnect -> safeToDisconnect
retry      -> safeToMutate
validate   -> safeToMutate
rediscover -> safeToMutate
~~~

Unknown action remains a no-op.

## 8.3 U1 tests added to the existing packet

In addition to the named U1 tests already required, add:

~~~text
safePolicyBlocksConnectDuringAuthorityLoss()
safePolicyAllowsDisconnectDuringAuthorityLoss()
safePolicyBlocksAllCommandsBeforeHandshakeSnapshot()
programmaticBlockedMutationSendsNoFrame()
blockedProfileSwitchDoesNotChangeOptimisticProfile()
blockedMembershipEditDoesNotChangeOptimisticMembership()
diagnosticsReadAllowedDuringAuthorityLoss()
diagnosticsCaptureAllowedDuringAuthorityLossWhenNoTransition()
modeTransitionBlocksDiagnosticsCaptureButNotRead()
disconnectPolicyClearsOnSocketLoss()
~~~

---

# 9. U2 — FakeCore schema identity

Detailed packet:

~~~text
docs/desktop-ui-executor-coverage-plan-2026-11-11.md §5
~~~

FakeCore is a schema/state simulator, not a Windows product fallback.

It implements the same:

~~~text
safeToMutate
safeToDisconnect
diagnosticsAvailable
diagnosticsMutable
~~~

rules from U1 so QML behavior does not depend on backend kind.

Required FakeCore scenarios include:

- local stopped;
- local ready;
- managed healthy;
- managed authority lost;
- transition prepared/config_written/marker_written;
- API incompatible;
- reconnect/no authoritative snapshot;
- v4-only ready;
- v6-only ready;
- IPv6 disabled;
- selected conflict/denial/park;
- nested managed_interfaces.

Windows FakeCore reports Windows Leshy capability consistently with real core,
but normal production startup still chooses RealCoreClient unless --fake was
explicitly supplied.

---

# 10. U3 — one fail-closed presentation policy for QML and tray

The older UI packet listed only part of the call sites. Use this complete set:

~~~text
desktop/qml/Main.qml
desktop/qml/Pages/DiagnosticsPage.qml
desktop/qml/Drawers/ProfileDrawer.qml
desktop/qml/Controls/KConnectControl.qml
desktop/qml/Controls/ConnectCircle.qml
desktop/qml/Controls/KRoleDetailDrawer.qml
desktop/src/DesktopIntegration.h
desktop/src/DesktopIntegration.cpp
desktop/tests/UiBehaviorTest.cpp
desktop/tests/TrayMenuTest.cpp
desktop/tests/TrayLiveTest.cpp
~~~

Every network/config mutation consumes Core.safeToMutate or
Core.safeToDisconnect. There is no separate local QML safety formula.

Exact call-site policy:

~~~text
Main aggregate action:
    DISCONNECT -> safeToDisconnect
    CONNECT    -> safeToMutate

profile selector / profile create:
    safeToMutate

ProfileDrawer import:
    safeToMutate

role action:
    disconnect -> safeToDisconnect
    all other production role actions -> safeToMutate

role membership edit:
    safeToMutate

remove tunnel:
    safeToMutate

routing list save:
    safeToMutate

bypass/default route:
    safeToMutate

role IPv6 policy:
    safeToMutate

refresh diagnostics:
    diagnosticsAvailable

diagnostics capture toggle:
    diagnosticsMutable

DesktopIntegration autostart:
    independent local desktop setting; no core safety gate

show/hide/quit:
    independent local desktop action; no core safety gate
~~~

## 10.1 Tray is part of the safety surface

Current DesktopIntegration::refreshMenu enables aggregate connect action from
only:

~~~text
coreState != Unavailable/Error
~~~

Replace that policy.

Tray action enabled state:

~~~text
if aggregateActionText == DISCONNECT:
    enabled = CoreBackend::safeToDisconnect()
else:
    enabled = CoreBackend::safeToMutate()
~~~

Tray state text must also obey the same "never Protected during managed
authority loss" rule as Main.qml.

Add:

~~~text
trayAuthorityLossNeverClaimsProtected()
trayConnectDisabledWhenMutationUnsafe()
trayDisconnectAvailableDuringAuthorityLoss()
trayDisabledBeforeAuthoritativeReconnectSnapshot()
~~~

## 10.2 Safety banner

Use one banner with stable objectName:

~~~text
routeAuthorityBanner
~~~

Priority of explanation:

~~~text
1 API incompatible
2 mode transition
3 managed route authority lost
4 reconnect/no authoritative snapshot where relevant
~~~

Do not leak full activation/transition IDs.

## 10.3 Mode/authority diagnostics rows

`desktop/qml/Pages/DiagnosticsPage.qml` must expose the current core contract
without reconstructing it.

Add stable rows/object names:

~~~text
diagStartupReady
diagManagedMode
diagModeGeneration
diagModeTransition
diagActivationFingerprint
diagTransitionFingerprint
diagRouteAuthority
diagRouteAuthorityError
~~~

Values come only from CoreBackend properties.

Rules:

- fingerprints show only the core-provided redacted fingerprints;
- empty fingerprint renders "—";
- mode transition renders "none" when no journal is active;
- route authority renders "ready"/"not ready";
- routeAuthorityError is visible only when nonempty;
- no full ActivationID, transition ID or auth token is ever accepted by the
  backend/QML model.

Add Layer-B tests:

~~~text
diagnosticsRenderModeGenerationAndFingerprints()
diagnosticsNeverRenderFullAuthoritySecrets()
diagnosticsRenderAuthorityError()
~~~

## 10.4 Clipboard import is local; Add is a mutation

`pasteImportButton` remains usable when core mutation is unsafe because it
only copies local clipboard text into the editor.

`addTunnelButton` obeys:

~~~text
enabled =
    Core.safeToMutate
    && importField.text.trim().length > 0
~~~

The import preview/description remains local and may render while mutation is
blocked.

Layer-B test uses the real Qt clipboard under the shared offscreen
QGuiApplication:

~~~text
QGuiApplication::clipboard()->setText(<fixture link>)
open ProfileDrawer
click pasteImportButton
assert importField.text == fixture link
assert zero Core mutation calls
force safeToMutate=false
assert addTunnelButton disabled
invoke blocked import programmatically
assert RealCore/FakeCore mutation counter unchanged
~~~

Required test name:

~~~text
clipboardPasteIsLocalAndImportHonorsSafetyGate()
~~~

---

# 11. U4 — production-equivalent QML bootstrap

Detailed packet:

~~~text
docs/desktop-ui-executor-coverage-plan-2026-11-11.md §7
~~~

Create one shared test bootstrap:

~~~text
desktop/tests/support/UiTestFixture.h
desktop/tests/support/UiTestFixture.cpp
desktop/tests/support/QmlWarningGuard.h
desktop/tests/support/QmlWarningGuard.cpp
~~~

It owns:

1. QQuickStyle::setStyle("Basic") before Controls imports;
2. Core context;
3. Desktop context;
4. ThemeManager context;
5. SystemIconProvider;
6. qrc:/qml/Main.qml loading;
7. warning capture.

Apply it to every full-QML suite. Do not maintain separate miniature bootstrap
copies in RealCoreUiTest and RealCoreMatrixTest.

Unexpected warnings are failures, not log decoration.

---

# 12. U5 — hermetic real-core fixture and exact core path architecture

This stage intentionally lands before G/H because it modifies core startup
plumbing.

Detailed UI packet §8 is supplemented here with an exact implementation.

## 12.1 New core runtime-path value object

Add:

~~~text
toad/internal/control/runtime_paths.go
~~~

Define:

~~~go
type RuntimePaths struct {
    LeshyConfig       string
    RoutingDir        string
    BypassConfig      string
    LeshyPublication  string
}

func (m *Manager) SetRuntimePaths(paths RuntimePaths) error
~~~

Contract:

- may be called only before StartupManagedAuthority;
- empty field means existing production default;
- non-empty paths are cleaned with filepath.Clean;
- SetRuntimePaths does not create files;
- once StartupManagedAuthority begins, later SetRuntimePaths returns an error;
- production serviceOptions omits overrides and retains current defaults.

Manager existing internal fields remain the implementation storage:

~~~text
m.leshyConfigPath
m.routingDir
m.bypassConfigPath
m.leshyPublicationDir
~~~

Add exactly one helper:

~~~go
func (m *Manager) leshyPublicationDirectory() string
~~~

It returns `m.leshyPublicationDir` when set and
`config.DefaultLeshyVPNDir()` otherwise.

Change:

~~~text
toad/internal/control/config_api.go
    (*Manager).buildLeshyZones
~~~

to pass `m.leshyPublicationDirectory()` into `config.BuildLeshyZones`.
The current direct `config.DefaultLeshyVPNDir()` call is forbidden after U5.

Do not add a second path source.

Add a manager boolean that closes runtime-path configuration at the beginning
of StartupManagedAuthority.

## 12.2 serve CLI

Extend only development/test serve flags:

~~~text
kikimora-core serve
    --leshy-config <path>
    --routing-dir <path>
    --bypass-config <path>
~~~

Existing flags remain:

~~~text
--config-dir
--state-dir
--leshy-publication-dir
--socket
--toad-binary
~~~

Add fields to serveOptions:

~~~text
leshyConfig
routingDir
bypassConfig
diagnosticsHostSources *bool
~~~

The existing `leshyPublicationDir` serveOptions field is also passed into
`RuntimePaths.LeshyPublication`; the same exact value continues to configure
`leshy.FileBridge`. Generated Leshy zone `route_target` and FileBridge must
therefore point at one identical publication root.

Add serve flag:

~~~text
--diagnostics-host-sources=true|false
~~~

The console `serve` default is true. `serviceOptions()` leaves the pointer
nil, and runServe interprets nil as true, so packaged production service
behavior cannot change accidentally from a zero-value bool.

runServe order:

~~~text
acquire core state lock
construct Manager with deferred managed restore
SetRuntimePaths({
    LeshyConfig,
    RoutingDir,
    BypassConfig,
    LeshyPublication: opts.leshyPublicationDir,
})
StartupManagedAuthority(...)
wire desired store
SetDiagnosticsDir(...)
SetDiagnosticsHostSources(resolved diagnostics-host-sources value)
StartDiagnostics(...)
wire route manager/recovery/publication
Serve
~~~

SetRuntimePaths must happen before StartupManagedAuthority because committed
mode recovery reads/writes the generated Leshy config.

Windows service path does not pass these test/dev flags.

## 12.3 One generated-config path

Fix:

~~~text
toad/internal/control/api.go
    Handle("GetRoutingLists")
~~~

It currently reads zones from:

~~~text
config.DefaultLeshyConfigPath()
~~~

Change it to the Manager's:

~~~text
m.leshyConfigFile()
~~~

All generated-config reads/writes during a run use that one path.

## 12.4 Hermetic diagnostics and ambient host sources

Current diagnostics Collector still reads ambient product logs through
platform `logGlobs()` even when `hostSources=false`; the existing flag only
suppresses journal/event-log/networkState. That is not hermetic enough for
Layer C.

Modify:

~~~text
toad/internal/diagnostics/collector.go
toad/internal/control/control.go
toad/cmd/kikimora-core/main.go
~~~

Add Manager method:

~~~go
func (m *Manager) SetDiagnosticsHostSources(enabled bool) error
~~~

Contract:

- `SetDiagnosticsDir` must already have created the collector;
- the method returns an error when diagnostics are not configured;
- runServe calls it before `StartDiagnostics`;
- it is not exposed as a control API method;
- production default is true.

When `Collector.hostSources == false`, one collection pass must not:

- invoke journalctl;
- invoke wevtutil;
- expand/read platform `logGlobs()`;
- run networkState commands.

It may still write the core's own in-memory diagnostics snapshot and static
host/os metadata into the temp diagnostics spool.

Implement the ambient-file rule in `collectFiles` itself:

~~~go
if !c.hostSources {
    return nil
}
~~~

so future callers cannot accidentally bypass the isolation.

In `toad/cmd/kikimora-core/main.go`, add:

~~~go
func resolvedDiagnosticsHostSources(value *bool) bool
~~~

with exact behavior:

~~~text
nil   -> true
true  -> true
false -> false
~~~

Console `serve` passes the parsed bool pointer; packaged service options leave
it nil.

Layer-C LiveCoreFixture always passes:

~~~text
--diagnostics-host-sources=false
~~~

This allows `diagnosticsCaptureRoundTrip()` to exercise the real collector
without reading the developer/CI host's installed product logs or network
state.

## 12.5 Core tests for runtime paths and diagnostics

Add:

~~~text
toad/internal/control/runtime_paths_test.go
toad/cmd/kikimora-core/serve_paths_test.go
~~~

Required:

~~~text
emptyRuntimePathsKeepProductionDefaults
runtimePathsOverrideAllFourConfigSurfaces
runtimePathsMustBeSetBeforeStartupAuthority
getRoutingListsUsesInjectedLeshyConfig
setRoutingListWritesOnlyInjectedRoutingDir
setBypassModeWritesOnlyInjectedBypassConfig
buildLeshyZonesUsesInjectedPublicationDir
fileBridgeAndGeneratedRouteTargetsSharePublicationDir
managedConfigTransactionUsesInjectedLeshyConfig
diagnosticsHostSourcesDefaultToTrue
diagnosticsHostSourcesFalseSkipsAmbientCollectors
serveFlagsReachManagerBeforeStartupAuthority
hermeticServeCreatesNothingOutsideTempRoot
~~~

`diagnosticsHostSourcesFalseSkipsAmbientCollectors` must enable diagnostics
capture and run a real collection pass while substituting/observing the command
and file-glob seams; zero ambient host command/log reads are allowed.

`hermeticServeCreatesNothingOutsideTempRoot` uses a temp root and every
override described below. It snapshots known product paths before/after and
requires no test-created file there.

## 12.6 Desktop LiveCoreFixture

Create:

~~~text
desktop/tests/support/LiveCoreFixture.h
desktop/tests/support/LiveCoreFixture.cpp
~~~

Use exact binaries passed by the test runner.

Fixture owns:

~~~text
<temp>/configs
<temp>/state
<temp>/publication
<temp>/providers
<temp>/leshy/config.toml
<temp>/leshy/domains
<temp>/leshy/bypass.json
<temp>/core.sock
<temp>/core-restart.pending
~~~

It starts the core with exactly:

~~~text
serve
--config-dir <temp>/configs
--state-dir <temp>/state
--leshy-publication-dir <temp>/publication
--leshy-config <temp>/leshy/config.toml
--routing-dir <temp>/leshy/domains
--bypass-config <temp>/leshy/bypass.json
--endpoint-provider-dir <temp>/providers
--socket <temp>/core.sock
--toad-binary <exact fake-toad helper>
--diagnostics-host-sources=false
~~~

Child environment includes exactly:

~~~text
KIKIMORA_RESTART_MARKER=<temp>/core-restart.pending
~~~

The existing RestartMarkerPath env seam is reused; do not add a second restart
marker flag.

Before launch create the empty providers directory. No helper may fall back to
`/usr/local/libexec/kikimora/endpoint-providers`.

The fixture asserts generated Leshy zone `route_target` files are rooted
under `<temp>/publication`, proving the Manager config and FileBridge share
the same publication root.

It passes every mutable/product path explicitly.

Deterministic roles/profiles/lists are the alpha/beta/work/home fixture from
the UI executor packet.

## 12.7 Layer-C scope is explicit

Hermetic Layer C proves real process + real IPC + real filesystem/config API.
It is not required to manufacture every privileged managed-authority failure
inside unprivileged CI.

Layer ownership is:

~~~text
Layer A:
    scripted protocol replies -> parser/API incompatibility/authority field maps

Layer B:
    FakeCore -> every safety-state UI variant

Layer C:
    real kikimora-core + real AF_UNIX/local socket
    local-mode startup/reconnect/profile/routing/config round trips
    actual current Snapshot field presence and transport behavior

Layer D:
    installed Ubuntu/Windows managed core
    real managed authority healthy/lost/recovery and selected-route truth
~~~

Therefore tests such as "managed authority lost reaches real UI" are mandatory
in Layer D and in A+B, not faked into Layer C by manually forging production
state files.

Layer C still verifies that a real core local-mode Snapshot maps the authority
fields with their real local-mode values.

This closes the older coverage ambiguity without weakening managed VM proof.

---

# 13. U6 — required suite wrappers

Add exactly:

~~~text
desktop/tests/run-required-suites.sh
desktop/tests/run-required-suites.ps1
~~~

Required groups:

~~~text
Layer A
    real-core-client-test
    role-list-model-test
    system-theme-test

Layer B
    ui-behavior-test
    tray-menu-test

Layer C
    real-core-e2e-test
    real-core-ui-test
    real-core-matrix-test
    tray-live-test
~~~

Wrapper failure conditions:

- child exit nonzero;
- mandatory QSKIP/SKIP;
- QML ReferenceError/TypeError/binding loop/load failure;
- QQuickStyle ordering warning;
- required-property/assignment QML warning;
- missing requested binary;
- LiveCoreFixture cannot reach compatible authoritative Snapshot.

Every suite log is preserved under one artifact directory.

Do not parse only the final CTest summary.

---

# 14. U7 — Desktop UI GitHub workflow

Modify:

~~~text
.github/workflows/desktop-ui.yml
~~~

Required trigger scope:

~~~text
desktop/**
toad/**
VERSION
.github/managed-routing-companion.env
.github/workflows/desktop-ui.yml
~~~

on pull_request and push to master, plus workflow_dispatch.

Build core/test helper on:

~~~text
ubuntu-latest
macos-15
windows-latest
~~~

Use exact pinned Qt and LinguistTools.

Use current managed-routing Leshy pin, never historical ftelnov/leshy v0.4.0.

All OSes run Layer A/B/C through the required-suite wrapper.

Linux additionally runs deterministic screenshots and coverage once U10/U11
land.

U7 exit:

~~~text
Linux green
macOS green
Windows green
mandatory skips 0
unexpected warnings 0
exact source SHA printed
exact companion SHA printed/verified
~~~

The Desktop UI workflow is a test/coverage workflow, not the release artifact
owner. Remove its historical "Build native Linux release packages" /
"kikimora-linux" upload lane once U7 lands. Release-named Linux/Windows
artifacts are produced only by `.github/workflows/build-packages.yml` at J.

This prevents two workflows from emitting different packages with the same
product/version identity.

---

# P1 — unify release packaging before package VM acceptance

P1 is source work and must land before X1/G/H. Do not postpone these packaging
changes to Phase J: G5/G6/H6 must validate the same builders that later create
the release candidate.

## P1.1 One release artifact workflow

The sole release-artifact workflow fixed at P1 is:

~~~text
.github/workflows/build-packages.yml
~~~

Remove the release-package build/upload lane from:

~~~text
.github/workflows/desktop-ui.yml
~~~

Desktop UI CI may upload only test logs, JUnit, screenshots and coverage.

Every package job prints:

~~~text
Kikimora full source SHA
VERSION
Leshy requested ref
Leshy resolved full SHA
Qt version
~~~

and artifact checksums are retained with the workflow artifact.

## P1.2 Linux integrated release mode

Canonical builder stays:

~~~text
packaging/linux/build-release.sh
    -> packaging/linux/stage-release.sh
~~~

Add environment contract:

~~~text
KIKIMORA_REQUIRE_UI=1
~~~

Behavior:

~~~text
unset/0:
    preserve headless console/runtime staging for its independent contract

1:
    KIKIMORA_UI_BIN must name an executable
    missing UI is fatal
    stage UI + desktop entry + XDG autostart + icon
~~~

When UI is staged, the generated Debian Depends must be:

~~~text
existing runtime dependencies
+ libqt6core6t64 | libqt6core6
+ libqt6gui6t64 | libqt6gui6
+ libqt6network6t64 | libqt6network6
+ libqt6qml6 | libqt6qml6t64
+ libqt6quick6 | libqt6quick6t64
+ libqt6quickcontrols2-6 | libqt6quickcontrols2-6t64
+ libqt6widgets6t64 | libqt6widgets6
~~~

Keep:

~~~text
gnome-shell-extension-appindicator
~~~

as Recommends.

The UI-present package description must state that the desktop client is
included. The UI-absent package keeps the console/runtime description.

Keep the current headless contract:

~~~text
linux/tests/test_release_packaging.sh
~~~

Add:

~~~text
linux/tests/test_integrated_release_packaging.sh
~~~

The integrated test consumes already-built `.deb`, `.tar.gz` and
`SHA256SUMS`; it must not rebuild.

It verifies both archives contain:

~~~text
/usr/bin/kikimora-ui
/usr/local/bin/kikimora-core
/usr/local/bin/kikimora-toad
/usr/local/bin/leshy
/usr/share/applications/kikimora.desktop
/etc/xdg/autostart/kikimora.desktop
/usr/share/icons/hicolor/256x256/apps/kikimora.png
~~~

and verifies the exact Qt Depends set above plus matching archive checksums.

The Linux job in build-packages.yml builds the UI first and invokes the
canonical builder with:

~~~text
KIKIMORA_UI_BIN=<that exact binary>
KIKIMORA_REQUIRE_UI=1
KIKIMORA_LESHY_SRC=<exact pinned checkout>
~~~

Then it runs both headless-source contract and integrated-artifact contract.

## P1.3 Windows integrated release mode

Canonical builder remains:

~~~text
packaging/windows/stage.ps1
~~~

The Build packages release lane always supplies:

~~~text
-UiExe
-QtDir
-LeshyDir
-WintunDll
~~~

and never `-AllowMissingWintun`.

Keep:

~~~text
packaging/windows/test_package.ps1
~~~

as source/static contract.

Add:

~~~text
packaging/windows/test_release_payload.ps1
~~~

Parameters:

~~~powershell
-OutDir <already-built dist>
-RequireUi
-RequireLeshy
-RequireWintun
~~~

It inspects, without rebuilding, the produced MSI/zip/manifest/checksums and
requires:

~~~text
core + toad + wintun
Leshy runtime/service payload
kikimora-ui.exe
Qt runtime + QML + styles + qwindows + qoffscreen
MSVC runtime payload
UI shortcuts/autostart installer rows
KikimoraCore service rows
Leshy -> KikimoraCore dependency
manifest entries for mandatory components
checksums for every portable payload file
MSI File/Component/Feature rows for mandatory release components
~~~

A "UI payload regression skipped" path is forbidden in
`test_release_payload.ps1`.

## P1.4 P1 gate

On one exact source SHA require:

~~~text
headless Linux package contract GREEN
integrated Linux artifact contract GREEN
Windows source/static package contract GREEN
Windows integrated artifact contract GREEN
Build packages workflow GREEN
Desktop UI workflow emits no release-named package
~~~

G5/G6/H6 start only after this packaging architecture is fixed.

Suggested commit:

~~~text
fix(packaging): unify integrated desktop release artifacts
~~~

---

# T1R — freeze every corrected privileged acceptance input before G/H

> **Post-e7ec9c2 override:** the original T1 inventory below predates PROD4 and
> is incomplete. Execute T1R only after AUD1-AUD5. Detailed hardening contracts,
> package preflights and exact new inventory are in
> `docs/toad-steps/08d1-post-e7ec9c2-t1-audit-2026-11-16.md §7`.

T1R is test-source work only, but it still changes the repository SHA. Every
G/H/PROD4/install-lifecycle harness must be committed before X1. G/H execution
itself does not create or edit acceptance scripts.

In addition to the historical five Linux + seven Windows files below, T1R
**must** freeze and statically check:

~~~text
linux/tests/toad/managed-dual-profile-netns.sh
linux/tests/toad/fixtures/dns-dual-stub.py
linux/tests/toad/vm-disconnect-teardown-acceptance.sh
packaging/windows/test_dual_profile.ps1
~~~

Current audit blockers inside T1R:

~~~text
managed-dual-profile-netns.sh:
    shellcheck has SC2015 findings under the explicit T1 invocation

test_managed_reboot.ps1:
    missing source/Core/Leshy identity block and hash-pinned Prepare/Verify contract

managed-package-lifecycle-vm.sh:
    fresh can remove/purge installed Kikimora before read-only candidate validation

test_managed_package_lifecycle.ps1:
    FreshMsi/FreshPortable can remove the existing install before MSI/zip validation
~~~

Do not add broad lint exclusions or accept destructive invalid-artifact probes.

Required Linux files by the end of T1:

~~~text
linux/tests/toad/local-leshy-routing-netns.sh
linux/tests/toad/managed-leshy-routing-netns.sh
linux/tests/toad/managed-reboot-matrix-vm.sh
linux/tests/toad/managed-package-lifecycle-vm.sh
linux/tests/toad/mode-transition-crash-vm.sh       # existing, retained
~~~

Required Windows files by the end of T1:

~~~text
packaging/windows/test_managed_cutover.ps1          # existing, corrected
packaging/windows/test_state_layout_upgrade.ps1
packaging/windows/test_managed_leshy.ps1
packaging/windows/test_mode_transition_crash.ps1    # existing, retained
packaging/windows/test_managed_reboot.ps1
packaging/windows/test_managed_package_lifecycle.ps1
packaging/windows/test_release_payload.ps1
~~~

Their exact runtime contracts are fixed by:

~~~text
core remediation packet R1-R8 + §13.3
docs/roadmap.md §§15-16
docs/toad-steps/08d1-managed-selected-routes-completion.md §§20-22
~~~

No ad-hoc `/tmp/g1.sh`, one-off PowerShell session or uncommitted VM helper is
accepted once T1 lands.

## T1.1 Static/parser gates

Linux:

~~~text
bash -n <every tracked *.sh above>
shellcheck <every tracked *.sh above>
python3 linux/tests/toad/fixtures/test_dns_fixtures.py
~~~

Windows CI parses every required PowerShell script before VM use and runs every
non-privileged contract mode available from it. A syntax/parser failure is a
T1 failure, not a VM discovery.

All harnesses must:

- have deterministic argument parsing;
- reject missing mandatory binary/artifact paths before mutation;
- use one ERR/finally cleanup path;
- preserve the original failure exit code;
- print source/binary hashes at start;
- mutate only their named fixture namespace/adapters/files/routes;
- produce a failure evidence directory rather than deleting diagnostics.

## T1.2 No source edits during acceptance

After X1 starts, G/H scripts are immutable acceptance inputs.

If a G/H run exposes a harness bug:

~~~text
stop the current acceptance claim
fix the versioned harness
commit it
rerun T1R static/hosted acceptance-harness contract gates
rerun X1
restart the owning G/H phase from the corrected exact SHA
~~~

Do not patch a copy on the VM and continue counting rows as accepted.

Suggested commits:

~~~text
test(linux): version managed routing vm acceptance harnesses
test(windows): version managed routing vm acceptance harnesses
~~~

---

# X1 — combined-head revalidation after AUD1-AUD5, T1R and P1R

C8 initially re-accepts Phase F before desktop work. U5 changed core
startup/config-path and diagnostics plumbing, P1 changed packaging/workflow
sources, and the post-e7ec9c2 remediation changes profile/bypass/Leshy
invalidation plus the final acceptance inputs. Therefore no earlier exact-head
proof is carried forward blindly.

After T1R and P1R, freeze one exact combined SHA and rerun:

~~~text
git diff --check

cd toad
gofmt -l .
go vet ./...
go test -count=1 ./...
go test -race ./...

focused kikimora_test_failpoints Phase-F tests
release-absence proof
DNS fixture self-test
existing denial smoke
Windows cross-build
Windows package contract
Linux package contract
ShellCheck
~~~

Then require both workflows on that same SHA:

~~~text
Toad core: GREEN
Desktop UI: GREEN
Build packages: GREEN when triggered by the core/UI changes
ShellCheck: GREEN
~~~

U5-specific gates are mandatory:

~~~text
runtimePathsOverrideAllFourConfigSurfaces
fileBridgeAndGeneratedRouteTargetsSharePublicationDir
getRoutingListsUsesInjectedLeshyConfig
diagnosticsHostSourcesFalseSkipsAmbientCollectors
hermeticServeCreatesNothingOutsideTempRoot
~~~

X1 does not replace the native G/H VM gates. It proves that the combined
post-UI core has not invalidated Phase-F/nonprivileged contracts before
privileged testing starts.

If any Phase-F invariant regresses at X1:

~~~text
Phase F status -> REOPENED
fix the owning C/U stage
rerun X1 from the new exact SHA
~~~

Only the X1-green SHA may be deployed as the starting source for G1/H1.

---

# 15. G1-G6 — Linux core vertical on the combined head

Start only after R8A-R8C, P1R2, X1R2 and C8R are green on one exact source head.

Use SHA-scoped test artifacts:

~~~text
/tmp/kikimora-acceptance/<FULL_SHA>/
~~~

Never use the stale 739e1ab binaries copied into /usr/local/sbin during the
exploratory b751134 attempt.

## 15.1 G1

Use the exact versioned harness contract from remediation §13.3:

~~~text
linux/tests/toad/local-leshy-routing-netns.sh
~~~

Mandatory eight rows include 1000 A + 1000 AAAA in G1 itself.

## 15.2 G2

Use:

~~~text
linux/tests/toad/managed-leshy-routing-netns.sh
~~~

All parent §20 assertions are mandatory.

## 15.3 G3 exact existing harness

Do not invent a new crash harness.

Use:

~~~text
linux/tests/toad/mode-transition-crash-vm.sh
~~~

Run every Enable/Disable durable journal boundary required by the production
plan against the exact current binary.

Record case-by-case exit and restart result.

## 15.4 G4 reboot harness — missing plan now fixed

Add:

~~~text
linux/tests/toad/managed-reboot-matrix-vm.sh
~~~

CLI:

~~~text
managed-reboot-matrix-vm.sh
    --case <prepared|config-written|marker-written|generation-committed|selected-active|park-applying|park-retiring>
    --phase <prepare|verify>
    --core <absolute binary>
    --leshy <absolute binary>
    --work-dir <absolute persistent dir>
~~~

prepare phase:

- clears only its own prior case state;
- stages one exact durable boundary using the existing test failpoint/barrier
  mechanisms;
- verifies the expected on-disk journal/checkpoint before returning;
- writes <work-dir>/reboot-case.json with source SHA, case and expected state;
- returns 0 only when it is safe for the host to reboot.

Host then reboots ubuntu2604.

verify phase after SSH returns:

- reads the exact case file;
- starts/observes packaged service ordering as required by the case;
- requires core recovery before Leshy availability;
- validates generation/marker/journal/selected/Park result;
- compares unrelated route/rule snapshot;
- deletes only its own case marker on success.

No one-shot script may call reboot and then pretend to verify its own post-boot
state.

## 15.5 G5/G6 package harness — missing plan now fixed

Add:

~~~text
linux/tests/toad/managed-package-lifecycle-vm.sh
~~~

CLI:

~~~text
--mode fresh
--mode upgrade-local
--mode upgrade-schema1-empty
--mode upgrade-schema2
--mode upgrade-schema1-ambiguous
--candidate <absolute .deb>
--previous <absolute previous .deb>          # upgrade modes
--work-dir <persistent evidence dir>
~~~

> **2026-11-16 T1R override:** do not interpret "restores its own baseline"
> as the current harness behavior. The audited script does not restore the
> exact previous package/state. Package lifecycle acceptance now uses a
> disposable-fixture contract:
>
> - fresh starts only on a VM where Kikimora is not installed;
> - upgrade starts only on a clean VM, then the harness installs `--previous`;
> - candidate/previous artifacts are structurally validated before any
>   service/package mutation;
> - the host resets/reprovisions the disposable baseline between independent
>   modes;
> - the harness never purges an unexpected operator install to manufacture a
>   fresh row.
>
> Detailed preflight/failure-evidence architecture is in
> `08d1-post-e7ec9c2-t1-audit-2026-11-16.md §7.3-7.4`.

fresh must include install, managed smoke and reboot prepare/verify using G4
mechanism. Candidate removal at the end is optional only if the host resets the
disposable VM before the next independent mode; do not claim in-script baseline
restoration unless exact package + owned state are actually restored.

upgrade-schema1-ambiguous must prove abort + previous install/state preserved
within that row.

G5/G6 are not accepted from hand-entered apt/dpkg sequences.

---

# 16. H1-H6 — Windows core vertical on the combined head

Resolve win10 address immediately before use.

Use exact source/binary hashes.

## 16.1 H1

Use the pinned Leshy native route-registry acceptance plus current Kikimora
Windows route tests. Do not treat cross-build as native route proof.

## 16.2 H2

Add/run:

~~~text
packaging/windows/test_managed_leshy.ps1
~~~

Use exact Ready-Toad from the combined accepted source head.

## 16.3 H3 exact crash + reboot split

Existing transition crash harness:

~~~text
packaging/windows/test_mode_transition_crash.ps1
~~~

remains the process-crash gate.

Add the separate reboot harness:

~~~text
packaging/windows/test_managed_reboot.ps1
~~~

Parameters:

~~~powershell
-Case prepared|config_written|marker_written|generation_committed|selected_active|park_applying|park_retiring
-Phase Prepare|Verify
-Core <path>
-Leshy <path>
-WorkDir <persistent path>
~~~

Prepare/Verify semantics mirror Linux G4. The host reboots between invocations.

## 16.4 H4/H5

SCM dependency/readiness and auth/ACL checks are explicit rows in Windows
acceptance, not incidental diagnostics.

Extend:

~~~text
packaging/windows/test_managed_cutover.ps1
~~~

for H4/H5 rows that belong to clean cutover, and keep managed-success-specific
rows in test_managed_leshy.ps1.

Ordinary-user auth-key denial must be executed under a real non-admin token,
not inferred from icacls text alone.

## 16.5 H6 package harness — missing plan now fixed

Add:

~~~text
packaging/windows/test_managed_package_lifecycle.ps1
~~~

Modes:

~~~text
FreshMsi
FreshPortable
UpgradeLocal
UpgradeSchema1Empty
UpgradeSchema2
UpgradeSchema1Ambiguous
~~~

The state-layout-specific legacy local/managed/in-flight cases from C1 remain
in:

~~~text
packaging/windows/test_state_layout_upgrade.ps1
~~~

Do not duplicate or weaken them.

> **2026-11-16 T1R override:** `test_managed_package_lifecycle.ps1`
> must use the same disposable-fixture/preflight contract as Linux. Fresh MSI
> and portable modes reject an unexpected existing Kikimora before mutation;
> MSI/zip/previous artifacts are opened and structurally validated read-only
> before `Remove-InstalledKikimora`, service changes or msiexec mutation.

H6 exit requires both scripts green.

---

# 17. Phase I — v2-only managed compatibility cut

Run only after G and H are green.

Execute I1-I3 exactly from the production-readiness plan.

The UI ordinary API remains v3. The managed-selected-route v1/v2 capability
cut is between Leshy and the core; nevertheless Desktop UI CI must rerun on the
I commit because it watches toad/** and diagnostics/capability strings can
change.

I3 must rerun managed Linux and Windows smokes.

---

# 18. U8i/U9i/U10/U11 — finish desktop proof before candidate artifacts

> **2026-11-16 status correction:** this block was not actually complete when
> work reached U11. In the current recovery order its work is owned by UIR2-UIR5.

Current exact-head facts:

~~~text
U8i / UIR2:
    desktop/tests/guest-run-suites.sh is absent

U9i / UIR3:
    guest-run-suites.ps1 uses ErrorActionPreference=Continue,
    continues after readiness timeout and has no aggregate nonzero failure exit

U10 / UIR5:
    accessibility/geometry/DPR2 implementation exists
    visual goldens exist only under linux-6.9.2
    pinned Qt 6.8.3 golden evidence is absent

U11 / UIR4:
    overall line     76.20%  PASS >=75
    overall branch   61.20%  PASS >=60
    RealCoreClient   88.30%  PASS >=80
    RoleListModel    73.40%  FAIL <80
    DesktopIntegration 67.70% FAIL <80

U7 / UIR1:
    Desktop UI run 43821956899 FAIL on all three OSes
~~~

Do not lower coverage thresholds and do not QSKIP platform-specific U10/U11
work merely to restore CI. Exact repair points are in the 2026-11-16 production
audit.

These stages do not by themselves alter the core networking state machine, but
their acceptance must happen after PROD1-PROD5 because the real-core Desktop
matrix is part of the product behaviour proof.

## 18.1 U8i Linux runner implementation

Add:

~~~text
desktop/tests/guest-run-suites.sh
~~~

Implement the exact installed-Linux runner contract from the UI executor
packet, but do not claim release acceptance from source-tree binaries.

## 18.2 U9i Windows runner implementation

Repair:

~~~text
desktop/tests/guest-run-suites.ps1
~~~

It must aggregate failures/skips and exit nonzero.

Readiness timeout is a failure.

## 18.3 U10 accessibility/geometry/screenshots

Use the exact tests and screenshot names in the UI executor packet.

Add concrete support files:

~~~text
desktop/tests/AccessibilityUiTest.cpp
desktop/tests/VisualStateTest.cpp
desktop/tests/support/UiTestFixture.*
~~~

Register CTest names:

~~~text
ui-accessibility
ui-visual-state
~~~

Pinned Linux visual lane:

- fixed locale ru_RU unless a case explicitly tests untranslated English;
- Basic style;
- software renderer;
- fixed 360x720 reference size for golden images;
- additional geometry-only 340x620 and 480x800 cases;
- DPR 2 run is semantic/geometry only unless its rendering is stable enough to
  version independently.

Store reference images under:

~~~text
desktop/tests/golden/linux-6.8.3/
~~~

Do not mix golden images from different Qt versions.

## 18.4 U11 coverage exact files

Add:

~~~text
desktop/cmake/Coverage.cmake
desktop/tests/run-coverage.sh
~~~

Coverage build uses:

~~~text
-DKIKIMORA_ENABLE_COVERAGE=ON
~~~

and gcovr thresholds already fixed by the UI executor packet.

The runner invokes the same required-suite shell wrapper; coverage is never
collected from a reduced test set.

---

# 19. Phase J — exact release candidate artifacts

Execute J1-J5 only after:

~~~text
PROD1-PROD5 green
UIR1-UIR5 green
C8R green
AUD1-AUD5 + T1R + P1R + X1 green
G1-G6 green
H1-H6 green
I1-I3 green
all current core + desktop + package CI green
~~~

This supersedes the old shorthand `C1-C8/U1-U11 green`: the 2026-11-16
recovery stages are mandatory because they cover defects discovered after those
implementation stages had already been traversed.

Candidate artifacts must contain the exact UI and core source being accepted.

J does not redesign or repair packaging. All builder/contract/workflow source
changes belong to P1 and must already have passed G5/G6/H6. During J, allowed
packaging-related source changes are limited to the version/pin/provenance
edits explicitly required by J1-J3 in the production-readiness packet. Any
other packaging source fix sends the branch back to P1R -> X1 -> owning G/H
package gates.

## 19.1 P1 packaging source is frozen

The sole release-artifact workflow is:

~~~text
.github/workflows/build-packages.yml
~~~

`.github/workflows/desktop-ui.yml` may publish test logs/screenshots/coverage
but must not publish a second `kikimora-linux` or release-named package.

Both package jobs print and record:

~~~text
Kikimora full source SHA
VERSION
Leshy ref
resolved Leshy full SHA
Qt version used for the UI
artifact SHA256
~~~

## 19.2 Linux release candidate is the integrated canonical package

The canonical builder remains:

~~~text
packaging/linux/build-release.sh
    -> packaging/linux/stage-release.sh
~~~

J invokes it with:

~~~text
KIKIMORA_UI_BIN=<exact just-built desktop/kikimora-ui>
KIKIMORA_REQUIRE_UI=1
KIKIMORA_LESHY_SRC=<exact pinned Leshy checkout>
~~~

P1 must already have added `KIKIMORA_REQUIRE_UI` handling in `stage-release.sh`. J only uses that contract:

~~~text
unset/0:
    current optional-UI behavior remains for console/runtime contract tests

1:
    missing/non-executable KIKIMORA_UI_BIN is fatal
    staged package must contain UI + desktop entry + autostart + icon
~~~

Keep the existing headless contract:

~~~text
linux/tests/test_release_packaging.sh
~~~

It deliberately unsets KIKIMORA_UI_BIN and proves the runtime package can still
be staged/tested independently.

P1 must already provide the second contract for the artifact uploaded at J:

~~~text
linux/tests/test_integrated_release_packaging.sh
~~~

Input is the already-built `.deb`, `.tar.gz` and `SHA256SUMS`; it does not
silently rebuild a different package.

It must prove both archives contain:

~~~text
/usr/bin/kikimora-ui
/usr/local/bin/kikimora-core
/usr/local/bin/kikimora-toad
/usr/local/bin/leshy
/usr/share/applications/kikimora.desktop
/etc/xdg/autostart/kikimora.desktop
/usr/share/icons/hicolor/256x256/apps/kikimora.png
~~~

and that the `.deb` Depends field contains the runtime dependencies plus this
exact Qt runtime set:

~~~text
libqt6core6t64 | libqt6core6
libqt6gui6t64 | libqt6gui6
libqt6network6t64 | libqt6network6
libqt6qml6 | libqt6qml6t64
libqt6quick6 | libqt6quick6t64
libqt6quickcontrols2-6 | libqt6quickcontrols2-6t64
libqt6widgets6t64 | libqt6widgets6
~~~

`gnome-shell-extension-appindicator` remains a Recommends item, not a hard
dependency.

P1 must already have implemented `stage-release.sh` control-file generation conditionally:

~~~text
UI absent:
    current console/runtime Depends set; no Qt hard dependencies

UI present:
    same runtime Depends + exact Qt hard dependencies above
    product description says desktop client is included
~~~

Remove/replace the stale generated description saying the optional Qt UI is
packaged separately when the UI was actually staged.

The integrated contract also verifies `SHA256SUMS` matches the exact uploaded
archives.

## 19.3 Windows release candidate is one integrated payload

Canonical builder:

~~~text
packaging/windows/stage.ps1
~~~

J always passes:

~~~text
-UiExe <exact MSVC Release kikimora-ui.exe>
-QtDir <same Qt kit used to build UiExe>
-LeshyDir <exact pinned Leshy release payload>
-WintunDll <reviewed/pinned redistributable>
~~~

The release lane may not use `-AllowMissingWintun`.

Keep:

~~~text
packaging/windows/test_package.ps1
~~~

as the source/static packaging unit contract.

P1 must already provide the artifact-level contract:

~~~text
packaging/windows/test_release_payload.ps1
    -OutDir <the already-built J dist directory>
    -RequireUi
    -RequireLeshy
    -RequireWintun
~~~

It inspects the existing MSI/zip rather than restaging. It must require:

~~~text
core + toad + wintun
Leshy service/runtime payload
kikimora-ui.exe
Qt runtime/QML/styles/windows+offscreen platform plugins
MSVC runtime payload
UI shortcuts/autostart installer rows
KikimoraCore service
Leshy -> KikimoraCore dependency
all expected manifest components
checksums for every staged portable payload file
MSI File/Component/Feature rows for mandatory release components
~~~

Any optional-UI skip message is fatal in this release contract.

## 19.4 Required candidate set

~~~text
Linux integrated .deb
Linux integrated .tar.gz
Linux SHA256SUMS
Windows integrated MSI
Windows integrated portable zip
artifact-level packaging contract logs
exact source/pin/version provenance
~~~

U8e installs the Linux integrated `.deb`.
U9e installs the Windows integrated MSI first; portable acceptance is the H6
secondary package mode and does not replace MSI installed-UI proof.

macOS build/staging CI remains useful but does not become native managed-routing
acceptance without a separate native macOS packet.

---

# 20. U8c/U8e/U9e — installed acceptance against the candidate

Do not run final installed-UI acceptance before J produces immutable candidate
artifacts.

## 20.0 The three lanes are DIFFERENT and not interchangeable

09G-W6.1 defines them explicitly, because the older text below let one lane's
green stand in for another's:

~~~text
U8c = installed-core Qt component compatibility
      desktop/tests/guest-run-suites.sh
      offscreen test binaries against the installed core socket

U8e = installed Linux desktop journey
      linux/tests/toad/installed-desktop-journey-vm.sh
      + desktop/tests/installed_desktop_journey.py
      + the real /usr/bin/kikimora-ui inside a real GNOME/Wayland session

U9e = installed Windows component/real-core lane
      desktop/tests/guest-run-suites.ps1
~~~

**U8c never substitutes for U8e.** U8c proves that the Qt components agree with
the installed core's API and semantics; it cannot prove the installed
executable launches, that a graphical session admits it, that first-run
authorization completes in-session, or that per-user XDG autostart behaves at
the next login. Those are U8e rows. Likewise G5 (the package/runtime lifecycle)
explicitly starts the core for its own transaction and is never U8e evidence.

U9e stays the Windows installed component/real-core lane until a separate
Windows real-shell first-run journey is designed (W1 is Linux-only). However
every W3-W5 cross-platform core/API semantic must pass U9e.

## 20.1 Ubuntu U8e

Install exactly the J candidate artifact and run the INSTALLED DESKTOP JOURNEY:

~~~text
linux/tests/toad/installed-desktop-journey-vm.sh \
    --phase fresh --candidate <deb> --expected-version <v> \
    --expected-source-sha <S> --expected-deb-sha256 <sha> ...
~~~

It launches the real packaged /usr/bin/kikimora-ui through the desktop session
machinery in the desktop user's real GNOME/Wayland session and drives it with
AT-SPI. The journey requires the full same-session first-run: one polkit
authorization, the SAME process reconnecting, core Ready with all roles off, and
the autostart off/on rows behaving at the next login.

The installed-CORE component lane runs alongside as U8c, never instead:

~~~text
desktop/tests/guest-run-suites.sh
~~~

against installed:

~~~text
kikimora-ui
kikimora-core
Leshy
real /run/kikimora/core.sock
~~~

Required managed assertions include:

- route authority healthy is rendered correctly;
- during a controlled core restart UI immediately becomes non-actionable;
- stale Protected is never retained;
- reconnect requires new compatible handshake + authoritative snapshot;
- family readiness visible;
- selected route diagnostics visible;
- tray follows the same safety policy;
- designated role connect/disconnect restores initial desired state;
- autostart restored to initial state.

Any inability to restore initial lab state is failure.

## 20.2 Windows U9e

Install exactly the J MSI/portable candidate.

Run repaired:

~~~text
desktop/tests/guest-run-suites.ps1
~~~

against installed AF_UNIX core.

Additionally prove real Windows production backend selection:

~~~text
backend=real-core
socket=C:/ProgramData/Kikimora/core.sock
~~~

No --fake flag in installed acceptance.

Verify ordinary desktop user can use non-privileged API while privileged mode/
route secrets remain inaccessible.

## 20.3 UI release evidence

U8c/U8e/U9e require (each lane records its own, and U8c's does not imply U8e's):

~~~text
runner exit 0
mandatory skips 0
unexpected warnings 0
candidate package hash exact
source SHA exact
initial state restored YES
~~~

---

# 21. U12 — desktop evidence/status closure

After U8e and U9e:

Update:

~~~text
docs/desktop-ui-core-audit-2026-11-10.md
docs/desktop-ui-test-execution-and-coverage-plan.md
docs/desktop-ui-executor-coverage-plan-2026-11-11.md
docs/ui-coverage-matrix.md
docs/toad-steps/08d1-execution-log.md
~~~

Do not rewrite historical findings as if they never existed.

Append a final acceptance record containing:

- exact Kikimora SHA;
- exact Leshy SHA/tag;
- Desktop UI workflow run ID;
- all OS job results;
- skip/warning counts;
- coverage numbers;
- Ubuntu candidate hash + runner result;
- Windows candidate hash + runner result;
- screenshots/evidence artifact names.

Only then mark UI/UI↔core accepted.

---

# 22. Phase K — real Linux workstation canary

Execute K1-K8 from the production-readiness plan after:

~~~text
candidate artifacts fixed
core Linux/Windows VM verticals green
installed Ubuntu/Windows UI candidate gates green
~~~

The real workstation canary is primarily a core/network release gate.
Do not run test-failpoint binaries there.

UI is not allowed to mutate the workstation automatically for canary setup.
Use production core/CLI operations and observe UI only if desired.

Dead-man rollback remains mandatory.

---

# 23. Phase L — final release

Release only when all rows below are green on the same candidate lineage.

~~~text
Core remediation C1-C8
Desktop U1-U7
Linux G1-G6
Windows H1-H6
v2-only I1-I3
Desktop U8i/U9i/U10/U11
candidate J1-J5
installed UI U8e/U9e/U12
real-host K1-K8
~~~

Then execute L1-L5.

No source change after canary and before tag except documentation/evidence that
does not alter produced artifacts. If source/artifact bytes change, return to
the owning acceptance phase.

---

# 24. Unified test ownership matrix

| Surface | Deterministic unit/model | Hermetic process/IPC | Privileged/installed |
|---|---|---|---|
| core state/config/API | Go unit + race | core test process | G/H |
| selected route/Park transactions | Go failpoint + fakes | tagged process seams | G2/H2 + crash/reboot |
| local Leshy route registry | Leshy unit | pinned native netns | G1/H1 |
| mode transaction | Go crash matrix | process failpoint harness | G3/H3 + reboot |
| package cutover/upgrade | package contract | — | G5/G6/H6 |
| RealCoreClient parser | Qt Layer A scripted server | — | installed UI |
| RoleListModel | Qt Layer A | — | indirectly |
| QML behavior/safety | FakeCore Layer B | real local core Layer C | U8e/U9e |
| tray | FakeCore menu test | real local core tray-live | U8e/U9e |
| accessibility/geometry | Layer B | — | smoke/evidence |
| managed authority lost UI | Layer A + FakeCore Layer B | not forged in Layer C | U8e/U9e managed scenario |
| source coverage | Linux gcovr | same required suites | — |

No layer substitutes for the one to its right.

---

# 25. Gate after every source stage

Before every commit:

~~~text
git diff --check
~~~

When Go changed:

~~~text
cd toad
gofmt -w <changed Go files>
go vet ./...
go test -count=1 ./...
~~~

Use focused tagged/privileged gates additionally when the owning stage requires
them.

When desktop changed:

~~~text
cmake -S desktop -B build/desktop-ui -DCMAKE_BUILD_TYPE=Release
cmake --build build/desktop-ui --parallel

QT_QPA_PLATFORM=offscreen \
QT_QUICK_BACKEND=software \
ctest --test-dir build/desktop-ui --output-on-failure -V
~~~

After U6, the required-suite wrapper is the authoritative desktop gate, not
bare CTest.

When core API/snapshot changed after U7:

~~~text
Desktop UI workflow is mandatory
~~~

because it watches toad/**.

A stage is not complete until its current exact-head required gates have
actually run.

---

# 26. Exact commit slices

Core remediation keeps the R packet's commit sequence.

Then use:

~~~text
fix(desktop): map current core authority and safety policy
test(desktop): align FakeCore with current core schema
fix(desktop): gate QML and tray mutations on backend safety policy
test(desktop): share production QML bootstrap and fail on warnings
test(control): expose hermetic runtime paths for desktop live-core tests
test(desktop): own real core fixtures in mandatory live suites
test(desktop): fail required suites on skips and warnings
ci(desktop): gate UI-core contract on all supported build OSes

fix(packaging): unify integrated desktop release artifacts
test(linux): version standalone leshy and managed reboot/package gates
test(windows): version managed routing vm acceptance harnesses

test(desktop): add installed Linux UI gate
test(desktop): make installed Windows UI gate fail closed
test(desktop): add accessibility and deterministic visual gates
ci(desktop): enforce native UI coverage

docs(release): record exact core and desktop acceptance evidence
~~~

Do not combine all core + UI remediation in one commit.

---

# 27. Explicit deferred/non-goals

Not part of this remediation/release path:

- redesigning the two-page UI into historical five tabs;
- new secret-editing tunnel settings API;
- silently editing protocol credentials from QML;
- advertising native macOS managed-routing acceptance without a new native
  vertical packet;
- VPN-over-VPN chains;
- using FakeCore as Windows production fallback;
- weakening exact route ownership for test convenience;
- treating CI success in unrelated jobs as replacement for a red mandatory
  job;
- using ad-hoc /tmp scripts as final VM acceptance.

The existing deferred transport-settings API remains a separate future feature.

---

# 28. Executor stop rules

The executor does not ask for architecture decisions.

Stop only when:

1. an exact external VM/dependency is unavailable and repository work cannot
   make the gate runnable;
2. a required native platform cannot be reached;
3. current source makes an invariant in this roadmap impossible.

For case 3:

- record the exact source contradiction;
- do not invent a substitute architecture;
- stop before weakening the invariant.

Ordinary compile/test failures are implementation work, not stop conditions.

---

# 29. Final completion definition

Kikimora current release line is complete only when one exact candidate lineage
has all of:

1. Windows legacy state migration proven.
2. Recovery barrier/test trigger/Ready-Toad/DNS fixtures corrected.
3. Phase F exact-head CI green.
4. UI consumes API v3 and all safety-relevant snapshot truth.
5. One C++ safety policy gates QML and tray.
6. Mandatory UI tests have zero skips/warnings.
7. Hermetic UI↔real-core tests cannot touch product filesystem state.
8. Desktop workflow runs on every core/API change.
9. P1 integrated Linux/Windows package contracts are green.
10. T1 contains every versioned privileged/reboot/package harness.
11. X1 is green on the exact combined pre-VM SHA.
12. Linux G1-G6 green.
13. Windows H1-H6 green.
14. v2-only managed compatibility cut green.
15. Accessibility/visual/source-coverage gates green.
16. Exact candidate packages built and hashed.
17. Installed Ubuntu UI gate green and state restored.
18. Installed Windows UI gate green and state restored.
19. Real Linux workstation canary green with rollback protection.
20. Exact evidence recorded.
21. Final source/tag/artifacts match the accepted bytes.

Only then proceed to publication.

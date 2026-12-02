# RCI API KeeneticOS — что используется (проверено на 5.02.B.5.0-4)

Запросы — `POST /rci/` с JSON-массивом команд; ответ — массив той же длины, в том же порядке.
С ПК нужна авторизация (`GET /auth` → `X-NDM-Realm`, `X-NDM-Challenge`; `POST /auth {login, password: sha256(challenge + md5(login:realm:password))}`).
Это схема `x-ndw2-interactive`; пароли, заданные на KeeneticOS 5, проверяются только схемой `x-ndw4-interactive` —
см. `docs/platform-findings.md`, «Вход в веб-интерфейс роутера».
Изнутри роутера — `http://127.0.0.1:79/rci/` с токеном доступа в заголовке `X-NDMA-TKN` (неверный или удалённый
токен — 403). Без токена на 5.02 запросы ещё проходят, но с предупреждением в журнале: такой доступ уберут.
Токены — `docs/research-rci-tokens.md`:

```json
[{"parse":"authentication token generate appquota"}]   → {"parse": {"id": 3, "value": "<56 символов>", "status": [...]}}
[{"show":{"authentication":{"token":{}}}}]             → {"show": {"authentication": {"token": {"3": {"id", "user", "user-data", "truncated-value", "expires", "last-access", ...}}}}}
[{"parse":"authentication token delete 3"}]            → message "removed a token for user \"admin\"."
```

Фикстуры: `testdata/rci_*.json` (сняты `tools/capture.ps1`, обезличены).

## История трафика хоста по приложению / категории

```json
[{"show":{"ntce":{"rrd":{"mac":"02:00:00:00:0a:01","application":true,"application-id":28,"attrib":"sumbytes","detail":1}}}}]
```
Ответ: `{"show":{"ntce":{"rrd":{"data":[{"t":"5314.500000","v":3418212}, …]}}}}` — 64 точки, новые первыми.
`t` — аптайм роутера в секундах (строка с дробной частью) на **конце** интервала, `v` — байты за интервал
`(t − шаг, t]`. В ответе только закрытые интервалы: точка `t` появляется, когда аптайм проходит `t`. Сетки отметок
всех `detail` совпадают (проверено 2026-12-02: точка `detail 1` равна сумме точек `detail 0` в `(t − 60, t]`).

| detail | шаг | окно |
|---|---|---|
| 0 | 3 с | ~3 мин |
| 1 | 60 с | ~64 мин |
| 2 | 180 с | ~3,2 ч |
| 3 | 1440 с | ~25,6 ч |

Категория: `"group":true,"group-id":2056` вместо `application`/`application-id` (формат ответа тот же — сверить по `rci_show_ntce_rrd_detail*.json`).
`attrib`: `rxbytes | txbytes | sumbytes | rxspeed | txspeed | sumspeed`.

Ошибки (в `status[]`, `status:"error"`):
- неизвестный ID: `ident: "Ntce::Database"`, `message: "\"<mac>\": ID 999999 not found."`;
- нет данных по хосту/приложению: `… application data is absent for host "<mac>"` (CLI) — трактовать как пустой ряд;
- неверные имена параметров: `ident: "Command::Root"`, `message: "no input …"`.

Неудачные варианты имён (для справки): `{"mac","application":28,"attribute"}`, `{"host","application":28,"attrib"}` → `no input`.

## Сетевой график (без разбивки по хостам)

```json
[{"show":{"ntce":{"chart":{"applications":true,"attributes":"sumbytes","detail":1,"items":"28,223"}}}}]
```
Так строит график веб-интерфейс «Монитор трафика». Параметр `mac` игнорируется → для квот по устройствам не подходит.

## Весь трафик хоста (без NTCE)

```json
[{"show":{"ip":{"hotspot":{"chart":{"items":"02:00:00:00:0a:03","detail":1,"attributes":"sumbytes"}}}}}]
```
Ответ: `chart.bar[] = {mac, bars: [{attribute, data: [{t, v}, …]}]}` — 64 точки, новые первыми, `t` — целый аптайм.
Шаги `detail` 0/1/2/3 — 3/60/180/1440 с, как у NTCE rrd. Хост без данных (незарегистрированный)
→ `status[]`: `ident: "Hotspot::Account"`, `message: "no data for host \"<mac>\"."` — в журнал не пишется; при
нескольких MAC в `items` ответ обрывается на таком хосте → одна команда на MAC. Фикстуры: `rci_show_ip_hotspot_chart_*.json`.

## Прочее
- `show ip hotspot` — хосты (`mac`, `name`, `hostname`, `ip`, `active`, `rxbytes`, `txbytes` — с загрузки роутера).
- `show ntce applications` / `groups` — каталог (`id-num`, `short`, `long`, `group-id`); ~1,2 МБ JSON, кэшировать.
- `show ntce status` — состояние сборщика (`accounter`, `database.hosts`) — индикатор здоровья учёта.
- `show clock date` — локальное время (`year…sec`), `tz[0].locality` (`Asia/Almaty`), `stdoffset`. Поле синхронизации NTP — найти в M1.

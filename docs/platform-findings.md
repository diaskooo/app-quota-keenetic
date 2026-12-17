# M1: проверки платформы (Keenetic Hero 4G KN-2310, KeeneticOS 5.02.B.5.0-4)

Дата: 2026-11-30. Статус: ✅ подтверждено, ⚠️ подтверждено с оговорками, ⏳ в процессе, ❌ не работает.

## T1.1 Entware во встроенной памяти — ✅
- Онлайн-установка: `opkg disk storage:/ https://bin.entware.net/mipselsf-k3.4/installer/EN_mipsel-installer.tar.gz`.
  Если диск уже задан, команда отвечает `disk is unchanged` и URL игнорирует → сначала `no opkg disk`.
- Установка ~80 с, журнал: `[1/5]…[4/5]`, `configured init script: "/opt/etc/init.d/rc.unslung"`. Строки `[5/5] … installed!` не было, но всё работает.
- Entware 2026.11, `/opt` = `/dev/ubi0_0` 55 МБ (занято ~10 МБ). `ndmc` — `/bin/ndmc`. Busybox урезан: нет `nohup`, `setsid`; есть `start-stop-daemon`, `wget` (с `--post-data`), `pidof`.
- SSH Entware: dropbear 2026.94, порт 222, `root`; пароль по умолчанию (`keenetic`) нужно сразу сменить (`passwd`).
  Вход по ключу ed25519 сервер отклоняет (причина не найдена; `authorized_keys` в `/opt/root/.ssh`, права верные) — пока вход по паролю.
- Перезагрузка: ping через ~100 с, Entware (порт 222) через ~115 с.

## T1.2 Проверки

| # | Проверка | Статус | Факт |
|---|---|---|---|
| 1 | RCI изнутри без авторизации | ✅ | `POST http://127.0.0.1:79/rci/` с JSON-массивом команд, без авторизации, ~70–110 мс на пакет из 8 команд. Формат rrd — `docs/rci-api.md`. |
| 2 | Синтаксис профилей | ✅ | Через RCI `parse` однострочно: `ntce filter profile X description "…"` / `type deny` / `application <short>` / `no … application <short>` / `enable`; профиль создаётся неявно первой командой. Назначение: `ntce filter assign host <mac> X`, снятие: `no ntce filter assign host <mac>`; удаление: `no ntce filter profile X`. Изменения действуют за ≤ 5 с для новых соединений. |
| 3 | Приоритет host vs interface | ⚠️ | Профиль хоста и профиль сегмента **суммируются**: с профилем хоста только `youtube` TikTok остаётся заблокирован профилем `interface Home`. Кэширование исключено косвенно (снятие YouTube из профиля хоста действует сразу). Следствие: в `aq_*` — только цели квот, базовый набор не копировать (упрощает R5). Хосты с собственным назначением (`filter assign host … ntce-profile0`, напр. TAB-01) теряют его при переназначении на `aq_*` — блокировки этого профиля должны оставаться в силе через профиль сегмента или переноситься (проверить для каждого хоста при enroll). |
| 4 | Обрыв идущего потока | ⚠️ | Блокировка — отбрасывание пакетов (таймаут, не RST). Тест на ноутбуке (YouTube в браузере): до блока 4,1 МБ/15 с; после блока поток падает за ~40 с до 0,45–1,1 МБ/15 с (не до нуля), после разблокировки — всплеск 6,8 МБ/15 с (дозагрузка буфера) → идущее видео, по-видимому, останавливается после исчерпания буфера; визуально пользователем не подтверждено. **Остаточный «трафик» во время блока (~30 КБ/с) выше порога минуты → минуты во время блокировки цели не засчитывать.** |
| 5 | Синхронизация часов | ✅ | `show ntp status` → `synchronized: true`, `accurate`; после загрузки синхронизировались за ~2 мин. Время/зона: `show clock date` (`tz[0].locality = Asia/Almaty`, `stdoffset = 18000`). |
| 6 | Память Go-процесса | ✅ | Пробник (HTTP-сервер + пакетный опрос RCI, `GOMEMLIMIT=12MiB GOGC=50`): опрос 5 с — RSS 4,3–7,6 МБ; опрос 60 с — RSS 2,3 МБ, пик 4,2 МБ. Система при работающем `ntced`: MemAvailable ~24 МБ (без ntced ~39 МБ), zram-своп 128 МБ. **Gate пройден** (≥ 20 МБ), но запас мал → бюджет сервиса RSS ≤ 10 МБ, `GOMEMLIMIT=8MiB`. |
| 7 | Автозапуск после перезагрузки | ✅ | `/opt/etc/init.d/S99aqprobe` (через `rc.func`) поднял процесс после перезагрузки без вмешательства. |
| 8 | Публикация через прокси | ✅ | См. ниже. |

### 8. Обратный прокси Keenetic
- Создание — только в контексте CLI (однострочная форма через RCI `parse` даёт `argument parse error`):
  ```
  ip http proxy <name>
      upstream http 127.0.0.1 <port>
      domain ndns
      auth
      security-level public
  ```
- Адрес: `https://<name>.<имя-KeenDNS>.keenetic.name`. У роутера серый WAN (`192.168.100.x`) → имя указывает на облачный адрес Keenetic (`198.51.100.11`) и из дома, и снаружи; HTTP→HTTPS редирект (`ssl redirect`) добавляется сам.
- Авторизация: `401` + `WWW-Authenticate: Basic realm="Keenetic Hero 4G"` → логин/пароль пользователя Keenetic.
- На upstream приходит: `Host: 127.0.0.1` (подменяется), **`Origin` и `Referer` вырезаются**, заголовок `Authorization` не передаётся;
  пользовательские заголовки (`X-Requested-With`) и `Sec-Fetch-Site` передаются.
- **Вывод для защиты от CSRF** (браузер сам подставляет Basic-учётку на межсайтовых запросах): изменяющие запросы принимать только
  с собственным заголовком (например `X-AQ-Request: 1`, CORS-preflight сервис не одобряет) и при `Sec-Fetch-Site` ≠ `cross-site`.
  Проверка `Origin` из плана (AC11) невозможна — заменить.

## Назначение профилей хосту (проверено 2026-11-30, M3)
- `ntce filter assign host <mac> <profile>` **добавляет** профиль: у хоста может быть несколько профилей одновременно
  (в running-config — несколько строк `filter assign host <mac> …`).
- `no ntce filter assign host <mac> <profile>` снимает один профиль; `no ntce filter assign host <mac>` — все.
- Следствие: appquota добавляет хосту свой профиль `aq_<mac>` **вторым** и кладёт в него только цели квоты; собственные
  профили и назначения пользователя не трогаются вовсе. Копирование базы (R21) и файл enrollment с write-ahead (R1)
  не нужны — удаление = снять `aq_*` и удалить профиль. Первоначальное предположение «один профиль на хост» было неверным.

## E2E блокировки (M3, 2026-11-30, ноутбук, YouTube в браузере)
- Учёт: ~10 мин просмотра → +10 мин в правиле (32 → 42). Блок по лимиту в 19:05:25 — в тот же опрос, когда used = limit (опрос 60 с).
- Ручные действия через API (`+10 мин`, «заблокировать», «снять до конца дня»): применяются за ~2 с; без `X-AQ-Request` — 403.
- Трафик YouTube во время 3-минутного блока: 1,4 МБ/15 с → 0,2–0,5 МБ/15 с (30–60 с, буфер и начатые соединения) →
  5–160 КБ/15 с (попытки соединений); после разблокировки всплеск 6,5 МБ/15 с (дозагрузка). Пользователь: при коротком блоке
  (85 с) видео «на секунду остановилось и пошло» — это буфер плеера; после 3-минутного блока YouTube заработал только после разблокировки.
- Не проверено отдельно: открытие YouTube в браузере во время блока по QUIC (UDP) — по трафику утечки не видно.

## Веб-интерфейс (M4, 2026-11-30)
- Каталог `show ntce applications` + `groups` (~1,3 МБ JSON) читается потоково (`json.Decoder.Token`), в памяти — только
  компактные записи (3699 приложений, 52 категории); кэш на 24 ч, выгружается после 15 мин без поиска.
  **Изменено (2026-12-02):** каталог остаётся в памяти (~0,5 МБ; чтение с роутера — 2–3 с на ответ RCI 1,28 МБ),
  цикл опроса загружает его после старта и обновляет раз в сутки, при ошибке — повтор через 10 мин, старая копия остаётся.
  RSS сервиса в простое — 2,2 МБ, пик — 7,3 МБ (`VmHWM`), так что постоянный каталог укладывается в бюджет.
  RSS сервиса после загрузки каталога — 7,7–8,3 МБ (бюджет 10 МБ), MemAvailable роутера ~28–30 МБ.
- 23 записи каталога имеют пробелы в short-имени (`Keenetic Cloud`, `MikroTik services`, …) — их нельзя подставить в
  `ntce filter profile … application <short>`; проверка конфига их отклоняет, поиск не показывает.
- Страница: vanilla JS, CSP `default-src 'self'` (без inline-скриптов и стилей); имена устройств из DHCP выводятся только
  текстовыми узлами. Проверено Playwright (Edge, эмуляция Pixel 7): нет горизонтальной прокрутки, нет ошибок в консоли,
  сохранение правила → `PUT /api/config` 200.
- Публикация (T4.3, 2026-11-30): `ip http proxy appquota` создан в CLI-контексте (SSH Keenetic, порт 22) и сохранён;
  `https://appquota.<имя-KeenDNS>.keenetic.name`: без логина — 401, с логином Keenetic — страница (CSP на месте), POST без
  `X-AQ-Request` — 403; сценарий Playwright через этот адрес — без ошибок, `PUT /api/config` 200.
  Пока прокси нет, KeenDNS отдаёт по любому поддомену админку роутера (`ip http security-level public`).
- Доступ из домашней сети без логина (2026-12-01): второй прокси `ip http proxy appquota-lan` (`security-level private`,
  `no auth`, тот же upstream), создан через `ndmc -c` из Entware и сохранён. Из LAN `https://appquota-lan.<имя-KeenDNS>.keenetic.name`
  — 200 без логина, POST без `X-AQ-Request` — 403. Имя резолвится во внешний адрес (hairpin), источник остаётся LAN.
  Компромисс: устройства с квотой тоже в LAN и могут открыть страницу.
  **Убрано (2026-12-02):** страница всегда требует входа (своя форма, пароль проверяет роутер), прокси `appquota-lan`
  удаляется при установке; из дома без KeenDNS — `lan_listen` (тоже со входом).

## Вход в веб-интерфейс роутера, `/auth` (2026-12-02)
- `GET http://127.0.0.1/auth` (порт 80, из Entware) → `401` и два `WWW-Authenticate`: `x-ndw2-interactive realm=… challenge=…
  session_cookie=…` и `x-ndw4-interactive endpoint="/auth" data="e30="`; cookie сессии живёт 20 с (`Max-Age=20`).
- **`x-ndw2`** (`sha256(challenge + md5(login:realm:password))`) пароль `admin`, заданный на KeeneticOS 5, **не принимает**
  (401 и с loopback, и с ПК) — у такого пароля нет ndw2-верификатора. Веб-панель сначала пробует ndw4, ndw2 — запасной.
- **`x-ndw4-interactive`** (восстановлено по JS веб-панели 5.02, проверено на роутере — вход `admin` проходит):
  1. `POST /auth {login, nonce: b64(16 байт)}` → 401, `X-NDM-Data` = b64 JSON `{salt (16 байт), nonce, iter: 2, memcost: 8}`;
  2. `key = Argon2id(password, salt, iter, memcost КиБ, 1 поток, 64 байта)`; `ck = HMAC-SHA3-512(key, "NDW4 Interactive Client Key")`,
     `sk = HMAC(key, "NDW4 Interactive Server Key")`, `stored = SHA3-512(ck)`;
     `msg = login1=L,nonce1=N1;iter2=I,memcost2=M,nonce2=N2,salt2=S;login3=L,nonce3=N2`;
     `POST {login, nonce: N2, proof: b64(ck ⊕ HMAC(stored, msg))}` → 401, `X-NDM-Data` `{signature}`;
  3. `signature` должна равняться `HMAC(sk, msg)` — иначе пароль неверен (для неизвестного пользователя ответ такой же,
     подпись-приманка); `POST {login, nonce: N2, "signature-proof": b64(ck ⊕ HMAC(stored, msg + ";signature4=" + signature))}` → 200.
  Argon2id на роутере — 3–11 мс.
- ❗ **`127.0.0.1/auth` отвечает 403 без запроса пароля, если удалённый доступ закрыт** (2026-12-17, KN-2310, 5.2.0; на форуме —
  5.2.2, aarch64). `ip http security-level public` → 401 и на `127.0.0.1`, и на адресе `br0`; `private` и `public ssl` →
  `127.0.0.1` — 403, `br0` — 401. Решает адрес назначения: исходящий адрес и `Host` не влияют. Настройка применяется
  через 5–10 с после команды. appquota при 403 идёт на адрес `br0` с исходящего `127.0.0.1` (из-за lockout-policy, ниже).
- Неудачные входы с `127.0.0.1` lockout-policy роутера не блокирует (`Netfilter::Lockout::Manager: "Http": system failed …
  invalid address '127.0.0.1'`) — от перебора защищает собственный лимит appquota (5 ошибок → 5 мин).
- ❗ В журнале при опросе RCI: `Core::Scgi::Auth::Handler: obsolete unauthenticated loopback RCI access will be removed soon,
  consider switching to access tokens`. Доступ к RCI на `127.0.0.1:79` без авторизации, на котором стоит appquota, в будущих
  прошивках уберут — понадобится авторизация RCI (токен доступа). Research, проверки T1–T9 и реализация — `docs/research-rci-tokens.md`: appquota с этой версии ходит в RCI с токеном
  (`X-NDMA-TKN`), выпущенным через `/bin/ndmc`.
- ❗ Права пользователя при входе — `show rc user` (≈340 байт, < 1 с): `{"show":{"rc":{"user":{"admin":{"tag":["cli","http",…]}}}}}`,
  без хешей паролей; аргумент `name` роутер игнорирует (отдаёт всех). Прежде appquota читал весь `show running-config` (≈24 КБ):
  при нехватке памяти (свободно ~6 МБ, `ndm` частично в свопе) первый запрос после простоя строится 5–10+ с — вход падал по
  таймауту 10 с (`права пользователя на роутере: … context deadline exceeded`), опрос — по таймауту клиента RCI 10 с.
  Неизвестное поддерево `show rc` → `{"show":{"rc":{"status":[{"status":"error",…"not found…"}]}}}` (запасной путь — running-config).
  Таймауты: один запрос RCI — 25 с, вход целиком — 30 с.
- Прокси `appquota`: `auth` выключается RCI-запросом `{"ip":{"http":{"proxy":{"name":"appquota","auth":{"no":true}}}}}`
  (ответ `"appquota": disabled authentication`), затем `system configuration save`.

## ❗ Инцидент: служба NTCE выключилась во время установки Entware
- В резервной копии 17:44 есть `service ntce`; после установки Entware (~18:00) строки нет ни в running-, ни в startup-config.
  После перезагрузки `ntced` не запущен (в журнале только `ntced: plugins are disabled`), TikTok **не блокировался**, учёт стоял (`database hosts: 0`).
- Вероятная причина — автоматическая обработка нехватки памяти (`ntce memory-watcher`, по умолчанию включена) во время установки.
  Подтвердить нельзя: журнал того периода потерян при перезагрузке.
- Восстановлено: `service ntce` + `system configuration save` → `ntced: loaded CSC plugin … ready for processing`, TikTok снова блокируется, `database hosts: 6`.
- Настройка `no ntce stats disable` перезагрузку пережила (`enabled statistics collector` при старте).
- **Следствия для проекта:**
  - health-check сервиса: `service ntce` в конфиге + процесс `ntced` + `show ntce status` (а не только «data is absent»);
  - при выключенной службе — громкий баннер в UI; авто-включение `service ntce` — **решение пользователя** (может бороться с memory-watcher);
  - бюджет памяти сервиса держать минимальным; рассмотреть `no ntce memory-watcher` только осознанно (риск OOM-перезагрузок).

## Прочее
- Ошибочные запросы rrd (`data is absent`, `ID … not found`) **пишутся в системный журнал** уровнем E. Опрос раз в 5 с по 12 рядам засорил журнал.
  → Сервис сначала берёт `show ntce hosts` (какие приложения реально есть у хоста) и запрашивает rrd только по ним; интервал ≥ 60 с.
- SSH-консоль Keenetic (порт 22) после серии быстрых подключений начала отвечать `invalid session`; лечится перезагрузкой. Сервис использует только RCI.

## Вкладка «Трафик» (2026-12-01)
- Данные — те же `show ntce rrd … sumbytes` по парам «устройство + приложение/категория», которые NTCE видел на хосте
  (`show ntce hosts` сейчас + отметки `seen` за период): запросы по отсутствующим парам пишут ошибки в журнал роутера.
- Объём: 1 час «все устройства × все приложения» — ~200–300 рядов, пачками по 120; ответ 2,5–6 с; RSS сервиса ~9 МБ.
  Лимит 480 рядов: в 1 дне по приложениям он достигается (показаны недавно активные пары, в UI — пометка).
- Сумма за 3 часа совпадает по порядку с «Монитором трафика» Keenetic (Instagram ~392 МБ против 372 МБ ↓ + 6,65 МБ ↑).
- После перезагрузки роутера история rrd начинается заново — график до перезагрузки пустой.

## Классификация в conntrack, QoS, лимиты скорости (2026-12-02, только чтение)
- `/proc/net/nf_conntrack`: у соединения есть `app=<id> grp=<id>`, MAC клиента, `[FASTNAT]`, `mark`/`nmark`/`sc` — последние
  с приложением не связаны. Совпадения iptables по приложению в ядре нет; DPI — через NFQUEUE (`ntce0`).
- Ряд rrd категории не равен сумме рядов её приложений по каталогу: категория соединения может отличаться от категории
  приложения в каталоге.
- `ppe software`, `no ppe hardware`; модулем ядра из qdisc — только `sch_cake`; `tc`, `iptables`, `conntrack` в системе нет.
- IntelliQoS: `ntce qos category <calling|gaming|streaming|work|surfing|other|filetransfering> priority <1–7>`.
- RCI-узлы `ip/traffic-shape/host`, `ip/traffic-shape/unknown-host`, `interface/Home/traffic-shape`, `ntce/upstream` существуют.
- Подробно и выводы: `docs/research-filters.md`.

## Лимит скорости устройства и приоритеты IntelliQoS: запись (2026-12-02)
Временные изменения без `system configuration save`, исходное состояние возвращено.
- `ip traffic-shape host 02:00:00:00:00:01 rate 2048 asymmetric 512` → в `running-config` та же строка,
  RCI `/rci/ip/traffic-shape/host` → `[{"mac": …, "rate": 2048, "upstream-rate": 512}]`. Команда без `asymmetric`
  заменяет лимит целиком; `no ip traffic-shape host <mac>` снимает; `no` для хоста без лимита — «No rate limit exists
  for host», без ошибки.
- `ntce qos category <группа> priority <n>`: приоритеты — перестановка, команда **меняет группы местами**
  (`streaming priority 7` → у filetransfering становится 3). В блоке `ntce` всегда все 7 строк ` qos category … priority …`;
  RCI `/rci/ntce/qos` → `{"category": [{"category": "calling", "priority": 1}, …]}`. Формы `no` нет; 8 — ошибка
  «priority value must be in [1..6] range» (при этом 7 принимается).

## Весь трафик устройства: `show ip hotspot chart` (2026-12-02, только чтение)
- `{"show":{"ip":{"hotspot":{"chart":{"items":"<mac>","detail":1,"attributes":"sumbytes"}}}}}` — ряд rrd по MAC,
  64 точки; шаги `detail` 3 / 60 / 180 / 1440 с, как у NTCE rrd (в ранних заметках у NTCE — 1350 с; на 5.2 — 1440 с, проверено 2026-12-02). Считает ndm без NTCE.
- Сумма ряда = `rxbytes`/`txbytes` хоста в `show ip hotspot` (64 бита, с загрузки роутера, не сбрасываются при
  переподключении к Wi-Fi); сумма по хостам ≈ WAN −4 %.
- `no data for host` (незарегистрированный хост — только агрегат `unregistered`) в журнал **не пишется**; но при
  нескольких MAC в `items` ответ обрывается на хосте без данных.
- `show ip hotspot` показывает текущий лимит скорости хоста: `traffic-shape: {rx, tx, mode, schedule}`.
- Подробно и выводы: `docs/research-traffic-throttle.md`.

## Профиль фильтра: постоянный блок, категория, расписание (2026-12-08, KeeneticOS 5.02.C.0.0-2)
Временный профиль на одном ПК, без `system configuration save`; всё удалено, running- и startup-config сверены.
- Блок приложения и категории (`group education`) — ≤ 5 с для новых соединений; если IP известен по DNS-ответу,
  отбрасывается уже SYN. Категория — у соединения: один сайт «той же» категории прошёл.
- SNI `www.youtube.com` на IP другого сервиса Google классифицирован как `google-apis` и не заблокирован.
- Новое в 5.2: `ntce filter profile <имя> schedule <расписание>`; `start` включает блок, `stop` снимает, текущее время
  при назначении не учитывается. ❗ `no ntce filter profile <имя> schedule` молча выключает блок (в конфиге остаётся
  `enable`), возвращает только `no … enable` + `enable`.
- Профиль с префиксом `aq_`, созданный вручную, сервис удаляет на ближайшем опросе.
- Подробно и выводы: `docs/research-permanent-block.md`.

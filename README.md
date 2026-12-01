# appquota

Суточные квоты времени на приложения для устройств домашней сети на роутерах Keenetic и Netcraze:
«YouTube — 2 часа в день», «игры — час в будни и три в выходные, с 15:00 до 21:00».

*Daily per-app screen-time quotas for Keenetic / Netcraze routers (KeeneticOS + Entware, mipsel and aarch64). Uses the router's traffic
classifier (NTCE) to count active minutes and the built-in application filter to block an app once the quota is spent.
Russian-language UI and docs.*

В KeeneticOS есть блокировка приложений по расписанию, но нет лимита «N минут в день». appquota добавляет его:
- **учёт** — раз в 5 минут читает поминутную статистику службы классификации трафика (NTCE): минута засчитывается,
  если трафик приложения за неё выше порога (по умолчанию 512 КБ);
- **блокировка** — когда лимит исчерпан или время вне разрешённого окна, добавляет устройству профиль «Фильтра приложений»
  `aq_<mac>` с целями правила; ваши собственные профили и назначения не меняются;
- **управление** — веб-страница (устанавливается на телефон как приложение): остаток на сегодня, +15/+30/+60 минут,
  заблокировать или разрешить до конца дня, правила, группы устройств, история по дням, трафик по устройствам и приложениям.

> **Статус.** Проект неофициальный и не связан с Keenetic и Netcraze. Проверен на одном роутере: Keenetic Hero 4G
> (KN-2310), KeeneticOS 5.02 (бета), Entware во встроенной памяти. Сборка для aarch64 (Netcraze Hopper NC-3811 и др.)
> собирается и проходит те же тесты, но на роутере пока не проверялась. Техподдержка производителя не консультирует
> по внешним пакетам — вопросы и сообщения об ошибках оставляйте в [Issues](https://github.com/diaskooo/app-quota-keenetic/issues).

## Как это выглядит

![Экран «Сегодня» на компьютере: карточки правил с потраченным временем, остатком и кнопками +15/+30 мин и блокировки](docs/img/today-desktop.png)

<p>
  <img src="docs/img/today.png" width="260" alt="Экран «Сегодня» на телефоне: остаток лимита по правилам и устройствам">
  <img src="docs/img/rules.png" width="260" alt="Экран «Правила» на телефоне: лимиты на будни и выходные и разрешённое время">
  <img src="docs/img/traffic.png" width="260" alt="Экран «Трафик» на телефоне: график трафика по приложениям за 3 часа">
</p>

<details><summary>Остальные экраны</summary>

<p>
  <img src="docs/img/history.png" width="260" alt="Экран «История» на телефоне: минуты в день за 30 дней и линия лимита">
  <img src="docs/img/groups.png" width="260" alt="Экран «Группы» на телефоне: устройства в группах и предупреждение о случайном MAC">
  <img src="docs/img/settings.png" width="260" alt="Экран «Настройки» на телефоне: пауза, частота опроса и порог активной минуты">
</p>

![Экран «Сегодня» в светлой теме на компьютере](docs/img/today-light.png)

</details>

Интерфейс повторяет оформление веб-панели Keenetic, светлая или тёмная тема выбирается по настройке устройства.
Данные на снимках выдуманы — это демо `go run ./tools/demo`.

## Требования
- Роутер Keenetic или Netcraze с KeeneticOS 5.x, поддержкой «Фильтра приложений» и Entware. Архив выбирается по архитектуре
  установщика Entware, который справка производителя называет для вашей модели:

  | Архив | Entware | Модели (примеры) | Проверено |
  |---|---|---|---|
  | `appquota-mipsel.tar.gz` | `mipselsf-k3.4` (`uname -m` → `mips`) | Keenetic Hero 4G (KN-2310) и другие на MT7621 | да |
  | `appquota-aarch64.tar.gz` | `aarch64-k3.10` (`uname -m` → `aarch64`) | Netcraze Hopper (NC-3811), Keenetic Hopper (KN-3811) | нет |

  Для моделей с Entware `mipssf-k3.4` (MIPS big-endian, установщик `mips-installer.tar.gz`) готовой сборки нет.
- Установлен Entware (OPKG) — на USB-накопитель с ext4 или во встроенную память, см. ниже.
- Включена служба классификации трафика (NTCE) и сбор её статистики. На моделях с ОЗУ меньше 256 МБ сбор по умолчанию
  выключен.
- Часы роутера синхронизируются по NTP (сутки и окна считаются по времени роутера).
- Свободно ~10 МБ ОЗУ при работающем NTCE. В `/opt`: ~9 МБ постоянно, на время установки или обновления — ~30 МБ
  (архив, распакованный бинарник, новая копия рядом со старой).

## Установка

### 1. Статистика NTCE
В CLI роутера (SSH на порт 22 под администратором Keenetic):
```
no ntce stats disable
system configuration save
```
Проверка: `show ntce status` — сборщик включён, через несколько минут в `show ntce hosts` появляются приложения устройств.

### 2. Entware
По официальной справке своей модели: компонент «Поддержка открытых пакетов» (OPKG), затем установка Entware
- на USB-накопитель (ext4, плюс компонент «Файловая система Ext») — статья «Установка репозитория Entware на USB-накопитель»:
  [Keenetic Hero 4G](https://support.keenetic.ru/hero-4g/kn-2310/ru/20980.html),
  [Netcraze Hopper](https://support.netcraze.ru/hopper/nc-3811/ru/20980.html);
- во встроенную память — статья «Установка OPKG Entware во встроенную память»:
  [Keenetic Hero 4G](https://support.keenetic.ru/hero-4g/kn-2310/ru/18482.html),
  [Netcraze Hopper](https://support.netcraze.ru/hopper/nc-3811/ru/18482.html).
  Установщик предупреждает, что этот вариант мало проверен; флеш-память изнашивается от записи — appquota пишет
  состояние не чаще раза в 10 минут, журнал держит в `/tmp`.

Архив установщика Entware зависит от архитектуры: `mipsel-installer.tar.gz` для Hero 4G,
`aarch64-installer.tar.gz` для Hopper NC-3811 (так указано в справке Netcraze).

После установки зайдите в оболочку Entware (SSH на порт **222**, `root`) и сразу смените пароль по умолчанию:
`passwd`. Установка Entware на роутере с 128 МБ ОЗУ может выключить службу NTCE из-за нехватки памяти — проверьте
`show ntce status` и при необходимости включите её снова (`service ntce`, `system configuration save`).

### 3. appquota
В оболочке Entware:
```sh
opkg update && opkg install curl
mkdir -p /opt/tmp && cd /opt/tmp
case "$(uname -m)" in aarch64) A=aarch64 ;; *) A=mipsel ;; esac
curl -fLO https://github.com/diaskooo/app-quota-keenetic/releases/latest/download/appquota-$A.tar.gz
tar -xzf appquota-$A.tar.gz && sh appquota/install.sh
rm -rf appquota appquota-$A.tar.gz
```
Архив распаковывается в `/opt/tmp`, а не в `/tmp`: `/tmp` на роутере находится в ОЗУ. Если архив не подходит
к роутеру, `install.sh` остановится до установки и подскажет нужный.

Или пакетом opkg — тогда appquota виден в `opkg list-installed`, а удаляется командой `opkg remove appquota`:
```sh
opkg update && opkg install curl
mkdir -p /opt/tmp && cd /opt/tmp
case "$(uname -m)" in aarch64) A=aarch64 ;; *) A=mipsel ;; esac
curl -fLO https://github.com/diaskooo/app-quota-keenetic/releases/latest/download/appquota-$A.ipk
opkg install ./appquota-$A.ipk && rm appquota-$A.ipk
```
Оба способа ставят одни и те же файлы; пакет можно поставить и поверх установки из архива.

Устанавливаются `/opt/sbin/appquota`, init-скрипт `/opt/etc/init.d/S99appquota` (запускается при загрузке роутера,
перезапускает сервис после сбоя), пустой конфиг `/opt/etc/appquota/config.json`. Сервис стартует в режиме **`dry-run`**
(«режим наблюдения»): считает минуты и показывает состояние правил, но роутер не меняет.

### 4. Веб-интерфейс
Сервис слушает только `127.0.0.1:8091`; наружу его публикует обратный прокси Keenetic через KeenDNS
(нужно имя KeenDNS, раздел «Доменное имя»). В CLI роутера (SSH, порт 22) — команды вводятся по одной:
```
ip http proxy appquota
upstream http 127.0.0.1 8091
domain ndns
auth
security-level public
exit
system configuration save
```
Страница: `https://appquota.<имя-KeenDNS>.keenetic.name`, вход — учётная запись пользователя Keenetic.

Необязательно — доступ из домашней сети без пароля, вторым прокси (имя `appquota-lan` — его удаляет `uninstall.sh`):
```
ip http proxy appquota-lan
upstream http 127.0.0.1 8091
domain ndns
no auth
security-level private
exit
system configuration save
```
Страница из домашней сети: `https://appquota-lan.<имя-KeenDNS>.keenetic.name`. Учтите: она будет открываться и с устройств,
на которые действуют лимиты.

### 5. Настройка и включение
1. «Группы» — создайте группу и добавьте в неё устройства из списка роутера.
2. «Правила» — приложение или категория (поиск по каталогу NTCE), лимит на будни и выходные, разрешённые окна времени.
3. Несколько дней посмотрите на «Сегодня» и «Историю» в режиме `dry-run`.
4. Включите блокировку: в `/opt/etc/init.d/S99appquota` замените `MODE=dry-run` на `MODE=run` и выполните
   `/opt/etc/init.d/S99appquota restart`.

Пример конфигурации — [`deploy/config.example.json`](deploy/config.example.json)
(на роутере — `/opt/share/appquota/config.example.json`).

### Телефон (PWA)
Откройте адрес KeenDNS в Chrome на Android → меню ⋮ → «Установить приложение». Нужен HTTPS (KeenDNS): по
`http://192.168.1.1:…` установка недоступна. Без сети приложение открывается с баннером «Нет связи с роутером».

### Обновление и удаление
- Обновление — те же команды, что в шаге 3: конфиг, состояние и выбранный режим (`run`/`dry-run`) сохраняются.
- Удаление: `sh /opt/share/appquota/uninstall.sh` — снимает профили `aq_*`, удаляет прокси `appquota` и `appquota-lan`,
  файлы сервиса. Ваши собственные профили фильтра не меняются.
- Установка пакетом: `opkg remove appquota` делает то же, но оставляет настройки в `/opt/etc/appquota`. Если роутер
  не дал снять профили, пакет не удаляется (а сервис остаётся остановленным) — исправьте ошибку и повторите.

## Ограничения
- Учёт по трафику: пауза не считается, фоновая подгрузка может добавить минуту. Точность — около минуты на сеанс.
- Блокировка — отбрасывание пакетов: идущее видео останавливается, когда кончается буфер плеера (до минуты).
- Устройства различаются по MAC. Телефоны со «случайным» (частным) MAC могут сменить адрес, и лимит перестанет
  действовать — интерфейс предупреждает о таких устройствах; отключите «Частный адрес Wi-Fi» для домашней сети.
- Трафик через VPN или прокси NTCE не распознаёт — такие приложения не учитываются и не блокируются.
- При нехватке памяти роутер может выключить службу NTCE; appquota показывает предупреждение и при
  `ntce_autorecover: true` включает её снова не чаще раза в час.
- После перезагрузки роутера статистика NTCE начинается заново. Учтённые за день минуты сохраняются на флеш-память
  раз в 10 минут, поэтому при внезапном отключении питания последние минуты могут потеряться.

## Безопасность
- Сервис слушает только `127.0.0.1`; доступ снаружи — через прокси Keenetic с авторизацией пользователя роутера.
- Изменяющие запросы принимаются только с заголовком `X-AQ-Request: 1` и не с чужих сайтов (защита от CSRF,
  прокси Keenetic вырезает `Origin` и `Referer`).
- Сервис меняет только профили с префиксом `aq_` и их назначения устройствам (и, при `ntce_autorecover: true`,
  включает выключенную роутером службу NTCE).
- Кто может открыть страницу, тот может снять лимиты: давайте доступ (учётную запись Keenetic, прокси без пароля)
  только взрослым.

## HTTP API (127.0.0.1:8091)
Изменяющие запросы (POST/PUT) — только с заголовком `X-AQ-Request: 1`.

| Метод и путь | Что делает |
|---|---|
| `GET /api/status` | состояние правил на сегодня, предупреждения, события |
| `GET /api/health` | 200/503 для мониторинга |
| `GET /api/config` → `{revision, config}` | текущая конфигурация |
| `PUT /api/config` ← `{revision, config}` | проверка, запись в файл, применение; 400 — ошибки проверки, 409 — конфиг изменён параллельно |
| `GET /api/hosts` | устройства роутера + группы + где замечены приложения правил (24 ч) |
| `GET /api/catalog?q=&limit=` | поиск приложений и категорий NTCE |
| `GET /api/history?days=` | итоги по дням + сегодня |
| `GET /api/traffic?by=app\|group\|host&range=3m\|1h\|3h\|1d&mac=&app=` | трафик по приложениям, категориям или устройствам |
| `GET /api/diag` | память процесса и роутера |
| `POST /api/rules/{id}/bonus` `{minutes}` · `/block` · `/unblock` · `/reset` | ручные действия на сегодня |
| `POST /api/pause` `{paused}` · `POST /api/uninstall` | пауза; снять все профили appquota |

## Разработка
Go (версия в `go.mod`), только стандартная библиотека, веб-интерфейс — vanilla JS без сборки (`go:embed`).

```powershell
pwsh ./build.ps1 vet       # gofmt + go vet
pwsh ./build.ps1 test      # тесты (с -race, если есть gcc)
pwsh ./build.ps1 build     # dist/<arch>/appquota: mipsel (linux/mipsle softfloat) и aarch64 (linux/arm64)
pwsh ./build.ps1 package   # dist/appquota-<arch>.tar.gz — архивы релиза
pwsh ./build.ps1 deploy -Router 192.168.1.1   # скопировать бинарник на роутер (SSH Entware, порт 222;
                                              # архитектура — по `uname -m` на роутере)
```
Веб-интерфейс без роутера, на синтетических данных: `go run ./tools/demo` → http://127.0.0.1:8090.
Релиз: тег `v*` → GitHub Actions собирает архивы и публикует их в Releases.

- Правила разработки и структура кода: [AGENTS.md](AGENTS.md)
- Платформа, NTCE, ограничения: [CONTEXT.md](CONTEXT.md)
- Проверки на роутере: [docs/platform-findings.md](docs/platform-findings.md), формат RCI: [docs/rci-api.md](docs/rci-api.md),
  Entware: [docs/research-entware.md](docs/research-entware.md)
- Фикстуры для тестов снимаются с роутера скриптом [`tools/capture.ps1`](tools/capture.ps1) и обезличиваются.
- Иконки: `go run tools/genicons/main.go`.

## Лицензия
[MIT](LICENSE). Программа предоставляется «как есть»; вы используете её на свой риск.

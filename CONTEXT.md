# Контекст платформы: квоты времени на приложения на Keenetic

Задача: ограничить время в приложении (например, YouTube — 2 часа в сутки) для выбранных устройств домашней сети.
В штатной KeeneticOS квот времени нет, есть только блокировка по расписанию (фиксированные окна).
Решение: сервис в Entware (OPKG) на роутере, который считает активные минуты по статистике NTCE
и добавляет устройству профиль «Фильтра приложений», когда лимит исчерпан.

## Роутер, на котором проверено

| Параметр | Значение |
|---|---|
| Модель | Keenetic Hero 4G (KN-2310), MIPS (MT7621, mipsle softfloat) |
| Прошивка | KeeneticOS 5.02.B.5.0-4 (5.2 Beta 5), канал `draft` |
| ОЗУ | 128 МБ, занято ~90 МБ при включённом сборе статистики NTCE |
| Entware | встроенная память `storage:` (UBIFS, ~55 МБ под `/opt`); на USB-накопителе с ext4 не проверялось |
| Доступ | RCI изнутри роутера `http://127.0.0.1:79/rci/` с токеном доступа (`X-NDMA-TKN`; без авторизации — устаревший способ, см. [docs/research-rci-tokens.md](docs/research-rci-tokens.md)); SSH Entware — порт 222, CLI Keenetic — порт 22 |

Сборка для aarch64 (Netcraze Hopper NC-3811: справка Netcraze предписывает Entware `aarch64-installer.tar.gz` из
`bin.entware.net/aarch64-k3.10`) собирается из того же кода, но на роутере не проверялась. Близкий Keenetic Hopper KN-3811 —
MT7981B (2 ядра, 1,3 ГГц), 512 МБ ОЗУ: ограничения по памяти ниже относятся к 128-МБ моделям.

Подробные результаты проверок: [docs/platform-findings.md](docs/platform-findings.md), формат RCI: [docs/rci-api.md](docs/rci-api.md),
установка Entware: [docs/research-entware.md](docs/research-entware.md).

## NTCE (служба классификации трафика)

- На моделях с ОЗУ < 256 МБ сбор статистики по умолчанию выключен (с KeeneticOS 5.1).
  Включение: `no ntce stats disable` + `system configuration save`. Выключение: `ntce stats disable`.
  Пока сбор выключен, `show ntce rrd …` отвечает `data is absent`.
- Полезные команды CLI / RCI:
  - `show ntce hosts` — распознанные приложения по хостам (поля rx/txbytes в этом выводе нулевые).
  - `show ntce rrd <mac> (application <id> | group <id> | attribute <id>) (rxbytes|txbytes|sumbytes|…speed) [detail]` — временной ряд по хосту.
  - `show ntce summary (application|group|attribute) sumbytes [detail N] [count N]` — топ по сети.
  - `show ntce status` — состояние сборщика, память, лимит датасетов.
- ID приложений YouTube: `28` youtube, `223` youtube-com, `771` youtube-music, `1020` youtube-go,
  `2087` youtube-kids, `2092` youtube-tv. Группа Streaming — `2056`.
- Фильтры:
  - `ntce filter profile <name>` → `application <short>`, `group <short>`, `type deny`, `enable`, `description`.
  - `ntce filter assign host <mac> <profile>` **добавляет** профиль хосту: профилей может быть несколько, их блокировки
    суммируются с профилем сегмента (`ntce filter assign interface Home <profile>`).
  - appquota создаёт для устройства свой профиль `aq_<mac>` и назначает его вторым; профили пользователя не трогает.

## Ограничения и риски

- Память: при работающем `ntced` свободно ~25–30 МБ → бюджет сервиса RSS ≤ 10 МБ (`GOMEMLIMIT=8MiB`).
- Точность: минута засчитывается, если трафик приложения за неё выше порога; пауза не считается,
  фоновая подгрузка может добавить минуту.
- Блокировка — отбрасывание пакетов: идущее видео останавливается после исчерпания буфера плеера (десятки секунд).
- Прошивка бета — поведение RCI/NTCE может меняться между сборками.
- Служба NTCE может выключиться при нехватке памяти (`ntce memory-watcher`) — сервис показывает предупреждение в UI
  и при `ntce_autorecover: true` включает службу снова (не чаще раза в час).

## Документация Keenetic

- Классификация трафика и IntelliQoS: https://support.keenetic.ru/hero-4g/kn-2310/ru/22949-traffic-classification-and-intelliqos.html
- Фильтр приложений: https://support.keenetic.ru/hero-4g/kn-2310/ru/55036-application-filter.html
- CLI: https://support.keenetic.ru/hero-4g/kn-2310/ru/18480-command-line-interface--cli-.html
- OPKG: https://support.keenetic.ru/hero-4g/kn-2310/ru/18481.html, описание компонента: https://support.keenetic.ru/hero-4g/kn-2310/ru/42407.html
- Entware на USB-накопитель: https://support.keenetic.ru/hero-4g/kn-2310/ru/20980.html,
  во встроенную память: https://support.keenetic.ru/hero-4g/kn-2310/ru/18482.html

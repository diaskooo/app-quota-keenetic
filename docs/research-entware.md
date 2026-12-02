# Research: Entware/OPKG на Keenetic (2026-11-30)

Статус фактов: **[офиц.]** — документация Keenetic/Entware, **[форум]** — forum.keenetic.ru, **[не подтв.]** — проверить на роутере.

## Установка во встроенную память (storage:, UBIFS)
- [офиц.] С KeeneticOS 3.7 «для некоторых моделей» можно ставить Entware в UBIFS-раздел NAND; статья есть в справке KN-2310,
  установка на роутере прошла успешно (см. `docs/platform-findings.md`, T1.1).
  https://support.keenetic.ru/hero-4g/kn-2310/ru/18482.html
- Лог установщика предупреждает: `UBIFS partition is not tested.`
- [форум] Бывают сбои автозапуска init.d после перезагрузки на NAND (KN-3610) и пропадание доступа.
- Инсталлятор: каталог https://bin.entware.net/mipselsf-k3.4/installer/ — `EN_mipsel-installer.tar.gz` (вариант из инструкций Keenetic). MT7621 → mipselsf-k3.4 — проверено установкой.
- Процедура [офиц.]: папка `install` на storage → положить архив (через SMB) → `opkg disk storage:/` (или онлайн: `opkg disk storage:/ <URL инсталлятора>`) → в журнале `"Entware" installed!` → `passwd root`, `opkg update`.
- SSH Entware: порт 222 (если установлен компонент SSH-сервера), `root`/`keenetic` — сменить.

## Установка на USB-накопитель (ext4) [офиц.]
- Основной путь из справки для моделей с USB: накопитель в EXT (рекомендуется ext4), компоненты «Поддержка открытых пакетов»
  и «Файловая система Ext». Архив установщика — в папку `install` в корне накопителя, затем накопитель выбирается на странице OPKG.
  https://support.keenetic.ru/hero-4g/kn-2310/ru/20980.html, https://support.keenetic.ru/hero-4g/kn-2310/ru/18481.html
- Нет вопроса износа NAND; с appquota на этом варианте не проверялось.
- Техподдержка Keenetic не консультирует по установке и настройке внешних пакетов — вопросы на forum.keenetic.ru («Открытые пакеты Opkg»).

## Управление KeeneticOS из Entware
- [форум] `ndmc -c '<команда>'` работает из Entware (путь — проверить `which ndmc`).
- [форум] RCI на `http://127.0.0.1:79/rci/...` доступен изнутри **без авторизации** (проверить на 5.2 beta).
- Изменения конфигурации сохранять `system configuration save` (иначе не переживут перезагрузку — логично, но формально **[не подтв.]**).
- RCI с ПК: `/rci/show/ntce/rrd` с параметрами mac/application/attrib/detail вернул `no input` → имена параметров отличаются от CLI, **выяснить** (по запросам веб-интерфейса). CLI-вариант `show ntce rrd <mac> application <id> sumbytes 1` работает.

## Автозапуск, хуки, cron [офиц.]
- OPKG-компонент после монтирования `/opt` запускает `/opt/etc/initrc`, а если его нет — `/opt/etc/init.d/*` по алфавиту с `start` (`stop` при отмонтировании).
- Хуки `/opt/etc/ndm/*.d/`: `wan.d`, `fs.d`, `time.d`, `schedule.d`, `ifcreated.d`, `iflayerchanged.d`, `ifipchanged.d`, `netfilter.d` и др.; `ifstatechanged.d` устарел с 4.0. Общая очередь, таймаут 24 с на скрипт.
  https://support.keenetic.ru/4g/kn-1212/en/42407-opkg-component-description.html
- Cron: `opkg install cron` → `/opt/etc/init.d/S10cron`, файл `/opt/etc/crontab` (формат с полем пользователя). Не смешивать с busybox crond.
  https://github.com/Entware/entware/wiki/Using-Cron

## Риски и откат
- Откат [офиц.]: `no opkg disk` → `no system mount storage:` → `erase storage:` → `system configuration save`.
- Износ NAND: в источниках нет данных → состояние держать в `/tmp` (RAM), на flash писать редко (снимок раз в N минут и при остановке).
- Судьба `/opt` при обновлении/сбросе прошивки **[не подтв.]** → сервис и установка должны переустанавливаться одной командой.

## Аналоги
- Готовой «дневной квоты на приложение через NTCE» не найдено. Есть только расписания доступа (HA gist), запрос фичи на форуме:
  https://forum.keenetic.com/topic/26675-dynamictimed-temporary-internet-access-in-parental-controls-timer-reward-duration/

## Формат данных NTCE rrd (проверено на роутере)
`show ntce rrd <mac> application <id> sumbytes <detail>` → 64 точки `{t, v}`, `t` — аптайм роутера (с), `v` — байт за интервал:

| detail | шаг | окно | соответствует в UI |
|---|---|---|---|
| 0 | 3 с | ~3 мин | «3 мин» |
| 1 | 60 с | ~64 мин | «1 час» |
| 2 | 180 с | ~3,2 ч | «3 часа» |
| 3 | 1440 с (в первой записи — 1350; перепроверено 2026-12-02) | ~25,6 ч | «1 день» |

Для квоты: `detail 1` — поминутные точки за последний час; опрос раз в 5–10 мин без потери данных.
Пример (планшет, YouTube, идёт просмотр): 3,5–4,1 МБ/мин.

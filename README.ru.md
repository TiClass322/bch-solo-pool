**Язык:** [English](README.md) | **Русский**

# bch-solo-pool

[![CI](https://github.com/TiClass322/bch-solo-pool/actions/workflows/ci.yml/badge.svg)](https://github.com/TiClass322/bch-solo-pool/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go)](https://go.dev/)
[![CGO](https://img.shields.io/badge/CGO-0%20(Pure--Go)-0ac18e)](#архитектура)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

Лёгкий **соло-пул для Bitcoin Cash (BCH)** на чистом Go (`CGO_ENABLED=0`, один статический бинарник, протокол Stratum v1). Работает напрямую с вашей собственной обрезанной нодой **Bitcoin Cash Node** (`-prune=550` — около **10–15 ГБ** на диске вместо 200+ ГБ) с **комиссией 0%**: если ваш майнер находит блок, вся награда (**3.125 BCH** + комиссии транзакций) целиком уходит сразу на ваш CashAddr-адрес.

> **Важно понимать:** соло-майнинг — это чистая математическая лотерея (пуассоновский процесс), а не стабильный ежедневный доход. Арендовать обычные VPS/серверы без ASIC бессмысленно — на CPU/GPU вероятность найти блок SHA-256 практически нулевая. Пул предназначен для подключения реальных SHA-256 ASIC-майнеров (WhatsMiner, Antminer, Bitaxe, NerdQAxe и др.).

---

## Какой сценарий выбрать?

| Ваша задача | Раздел инструкции | Что нужно | Время запуска |
|---|---|---|---|
| **Посмотреть и протестировать локально за 1 минуту** | [1. Быстрый демо-режим (`--demo`)](#1-быстрый-демо-режим-за-1-минуту-без-ноды-и-asic) | Только Go 1.27+ | ~1 минута |
| **Боевой запуск в майнет (Docker + обрезанная нода BCHN)** | [2. Продакшн в Docker (BCHN + Пул)](#2-продакшн-запуск-docker--обрезанная-нода-bchn) | Docker + 20 ГБ диска + 4 ГБ RAM | ~5 мин + синхронизация ноды |
| **Подключить WhatsMiner / Antminer / Bitaxe / NerdQAxe** | [3. Подключение реальных майнеров](#3-подключение-реальных-майнеров) | Запущенный пул + майнер | ~2 минуты |
| **Запуск без Docker (Windows / Linux / Raspberry Pi)** | [4. Запуск без Docker (отдельный бинарник)](#4-запуск-без-docker-отдельный-бинарник) | Go 1.27+ (+ нода BCHN для mainnet) | ~2 минуты |
| **Установка в 1 клик на UmbrelOS** | [`deploy/umbrel/`](deploy/umbrel/README.md) | UmbrelOS + нода Bitcoin Cash | ~3 минуты |

---

## Архитектура

```mermaid
flowchart LR
    subgraph Miners["Майнеры (Stratum v1 / TCP :3333)"]
        ASIC["WhatsMiner / Antminer / Bitaxe / NerdQAxe"]
        SIM["cmd/miner-sim (CPU-эмулятор)"]
        LOAD["cmd/loadgen (Нагрузочный тест)"]
    end

    subgraph Pool["bch-solo-pool (Один Pure-Go бинарник, CGO_ENABLED=0)"]
        GUARD["Anti-Flood Guard (CIDR, лимит IP, Token Bucket, 4KB строка, бан)"]
        STRATUM["Stratum v1 сервер (BIP320 AsicBoost, VarDiff, дедупликация)"]
        JOBS["Job Manager + BCH Builder (CashAddr, BIP34, CTOR)"]
        STORE["Кольцевой буфер + SQLite (WAL)"]
        WEB["Встроенный Live UI (go:embed) + SSE (/api/events)"]
        PROM["Prometheus (/metrics)"]
        TG["Telegram-уведомления (Блок / Лучшая шара)"]
    end

    subgraph Node["Источник шаблонов блоков"]
        BCHN["Нода BCHN (Pruned / Regtest) JSON-RPC + ZMQ hashblock"]
        MOCK["Встроенная криптографическая MockNode (--demo)"]
    end

    ASIC --> GUARD
    SIM --> GUARD
    LOAD --> GUARD
    GUARD --> STRATUM
    STRATUM <--> JOBS
    JOBS <-->|"getblocktemplate + submitblock + ZMQ"| BCHN
    JOBS <-->|"Mock GBT + проверка блоков"| MOCK
    STRATUM --> STORE
    JOBS --> STORE
    STORE --> WEB
    STORE --> PROM
    STORE --> TG
```

### Почему это именно BCH-нативный пул
- **Строго без SegWit:** в Bitcoin Cash нет Segregated Witness. Запрос `getblocktemplate` передаёт `"rules": []` (никогда не `"segwit"`), в coinbase нет witness commitment, сохраняется канонический порядок транзакций **CTOR**, а coinbase автоматически дополняется минимум до **65 байт** (правило BCH от мая 2023 года).
- **Точная криптография и адресация:** полная проверка CashAddr (`bitcoincash:`, `bchtest:`, `bchreg:`, P2PKH-20, P2SH-20, P2SH-32) через Polymod и Legacy Base58Check, минимальная кодировка высоты блока BIP34 (`OP_1..OP_16` для `1..16` + знаковый байт `0x00`), Stratum-перестановка `prevhash` и точное сравнение 256-битного таргета через `*big.Int`.
- **BIP320 AsicBoost (`version-rolling`):** согласование маски `0x1fffe000` (с проверкой `min-bit-count`), валидация `version_bits` и при проверке шар, и при сборке блока. Также поддержаны `mining.ping` и `mining.suggest_difficulty`.
- **Защита от перепутанной сети:** при подключении к реальной BCHN ноде пул проверяет, что `getblockchaininfo.chain` совпадает с `BCH_NETWORK`.
- **Ноль C-зависимостей (`CGO_ENABLED=0`):** статическая сборка без GCC под `linux/amd64`, `linux/arm64` (Raspberry Pi / Umbrel) и `windows/amd64`.

---

## 1. Быстрый демо-режим за 1 минуту (без ноды и ASIC)

Встроенный режим `--demo` поднимает криптографическую `MockNode` (правила `regtest`) и позволяет сразу увидеть работу пула, дашборда и нахождение тестовых блоков с помощью CPU-симулятора.

### Windows (PowerShell 5.1+)
> **Почему порт `18080` на Windows?** В Windows 11 порт `8080` часто зарезервирован системой (Hyper-V / WinNAT), что вызывает ошибку `access permissions` (`WSAEACCES`). Используйте `--web 127.0.0.1:18080`.

```powershell
# Терминал 1: запуск пула в демо-режиме
go run ./cmd/pool --demo --web 127.0.0.1:18080

# Терминал 2: запуск CPU-симулятора Stratum v1 (найдёт первые демо-блоки за несколько секунд)
go run ./cmd/miner-sim --pool 127.0.0.1:3333 --worker rig-01 --threads 2
```

### Linux / macOS
```bash
# Терминал 1: запуск пула в демо-режиме
go run ./cmd/pool --demo

# Терминал 2: подключение CPU-симулятора
go run ./cmd/miner-sim --pool 127.0.0.1:3333 --worker rig-01 --threads 2
```

Откройте в браузере:
- **Живой SSE-дашборд:** `http://127.0.0.1:18080` (Windows) или `http://127.0.0.1:8080` (Linux/macOS)
- **JSON API статуса:** `http://127.0.0.1:18080/api/status`
- **Метрики Prometheus:** `http://127.0.0.1:9090/metrics`

---

## 2. Продакшн-запуск: Docker + обрезанная нода BCHN

Самый надёжный способ для реального соло-майнинга: Docker Compose автоматически поднимет официальную ноду `uphold/bitcoin-cash-node` с `-prune=550` (займёт ~10–15 ГБ диска после синхронизации) и сам `bch-solo-pool`.

### Шаг 1: Скачайте репозиторий и создайте файл `.env`
```bash
git clone https://github.com/TiClass322/bch-solo-pool.git
cd bch-solo-pool
cp .env.example .env
```

Откройте `.env` в редакторе (например, `nano .env`) и обязательно поменяйте:
```ini
BCH_NETWORK=mainnet
# Укажите ВАШ настоящий адрес кошелька Bitcoin Cash (Electron Cash, Paytaca, Selene, аппаратный кошелёк):
PAYOUT_ADDRESS=bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a

# Придумайте надёжный логин и пароль для связи пула с нодой (без пробелов и символа #):
BCHN_RPC_USER=bchsolo_rpc
BCHN_RPC_PASS=super_long_random_password_12345

# Порты для веб-панели и Prometheus (открыты только на 127.0.0.1)
WEB_PORT=8080
METRICS_PORT=9090
```

> **Никогда не оставляйте тестовый адрес `bchreg:...` для `mainnet`!** Пул проверит формат адреса при старте и сразу остановится с ошибкой, если адрес не от нужной сети.

### Шаг 2: Запустите ноду и пул
Обязательно указывайте `--env-file .env`, так как compose-файл лежит в папке `deploy/`:
```bash
docker compose --env-file .env -f deploy/docker-compose.yml up -d --build
```
Если хотите также поднять Prometheus на `127.0.0.1:9091`:
```bash
docker compose --env-file .env -f deploy/docker-compose.yml --profile monitoring up -d --build
```

### Шаг 3: Дождитесь синхронизации ноды BCHN (IBD)
При первом запуске нода должна скачать и проверить цепочку блоков (в режиме `-prune=550` старые блоки удаляются на лету, остаётся ~10–15 ГБ). Пока идёт синхронизация, пул ждёт готовности ноды (`getblocktemplate` работает только после синхронизации).

Проверить прогресс синхронизации ноды:
```bash
source .env
docker exec bch-node bitcoin-cli -rpcuser="$BCHN_RPC_USER" -rpcpassword="$BCHN_RPC_PASS" getblockchaininfo
```
Смотрите поля `"verificationprogress"` (должно дойти до `0.9999+` / `1`) и `"initialblockdownload": false`.

Посмотреть логи пула:
```bash
docker compose --env-file .env -f deploy/docker-compose.yml logs -f bch-solo-pool
```
Когда нода синхронизируется, в логах появятся строки `new block template height=...` и `Stratum v1 server listening addr=[::]:3333`.

### Шаг 4: Как безопасно открыть веб-дашборд с VPS
Веб-интерфейс специально привязан к `127.0.0.1:8080`, чтобы никто посторонний из интернета не смотрел вашу статистику.
Если пул стоит на удалённом сервере, пробросьте порт к себе на компьютер по SSH:
```bash
ssh -N -L 18080:127.0.0.1:8080 user@IP_ВАШЕГО_СЕРВЕРА
```
После этого откройте в браузере на своём ПК: `http://127.0.0.1:18080`.

---

## 3. Подключение реальных майнеров

Пул протестирован на совместимость со стандартным Stratum v1 и BIP320 AsicBoost: **WhatsMiner**, **Antminer**, **Bitaxe**, **NerdQAxe**, **Avalon**, `cgminer`, `bfgminer`.

Что прописать в веб-интерфейсе майнера (раздел **Pool 1** / **Miner Configuration**):

| Поле в настройках ASIC | Что вводить | Пояснение |
|---|---|---|
| **Pool URL** | `stratum+tcp://<IP_ПУЛА>:3333` | Если пул в домашней сети — локальный IP ПК/Raspberry Pi (например, `192.168.1.50`). Если на VPS — внешний IP сервера. Не забудьте открыть порт `3333/tcp` в фаерволе (`ufw allow 3333/tcp`). |
| **Worker / User** | `whatsminer-01` (или любое имя) | Имя воркера для статистики (до 64 символов). Выплата всё равно идёт на `PAYOUT_ADDRESS` из настроек пула! |
| **Password** | `x` | Обязательно заполните `x` (многие прошивки не принимают пустой пароль). |

### Какую начальную сложность (`INITIAL_DIFF`) выбрать?
В пуле работает автоматический **VarDiff** (подстраивает сложность каждые 6 шар под темп ~1 шара в 10 секунд), так что через минуту майнер сам выйдет на оптимальную сложность. Но чтобы избежать лишней нагрузки в первую секунду, можно сразу задать стартовую `INITIAL_DIFF` в `.env`:

| Устройство | Примерный хешрейт | Рекомендуемый `INITIAL_DIFF` |
|---|---|---|
| NerdMiner / ESP32 | ~50–300 kH/s | `0.0001` |
| Bitaxe (Ultra / Supra / Gamma) | 0.5–1.5 TH/s | `512` |
| NerdQAxe++ | 4–6 TH/s | `2048` |
| Большой ASIC (WhatsMiner / Antminer S19/S21) | 80–200 TH/s | `16384` |

### Защита публичного порта Stratum через `ALLOW_CIDRS`
Если пул работает на публичном VPS, крайне рекомендуется указать в `.env` только ваш белый домашний IP (или подсеть фермы), чтобы отсекать случайные сканеры:
```ini
ALLOW_CIDRS=203.0.113.45/32,192.168.1.0/24
```

---

## 4. Запуск без Docker (отдельный бинарник)

Если у вас уже установлена нода Bitcoin Cash Node (`bitcoind`) напрямую в системе:

1. Убедитесь, что в вашем `bitcoin.conf` включены RPC и ZMQ:
   ```ini
   server=1
   prune=550
   txindex=0
   rpcuser=bchsolo
   rpcpassword=your_strong_password
   rpcbind=127.0.0.1
   rpcallowip=127.0.0.1
   zmqpubhashblock=tcp://127.0.0.1:28332
   ```
2. Соберите статический бинарник (без C-компилятора):
   ```bash
   # Linux / macOS:
   CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bch-solo-pool ./cmd/pool
   ./bch-solo-pool --help
   ```
   ```powershell
   # Windows PowerShell:
   $env:CGO_ENABLED="0"; go build -trimpath -ldflags="-s -w" -o bch-solo-pool.exe ./cmd/pool
   .\bch-solo-pool.exe --help
   ```
3. Запустите пул:
   ```bash
   ./bch-solo-pool \
     --network mainnet \
     --payout "bitcoincash:q..." \
     --rpc-url "http://127.0.0.1:8332" \
     --rpc-user "bchsolo" \
     --rpc-pass "your_strong_password" \
     --zmq "tcp://127.0.0.1:28332" \
     --stratum "0.0.0.0:3333" \
     --web "127.0.0.1:8080"
   ```

---

## 5. Настройка уведомлений в Telegram (по желанию)

Пул умеет мгновенно присылать сообщение при **нахождении блока** (без задержек) и уведомлять о новом **рекорде лучшей шары** (не чаще 1 раза в 5 минут):

1. Напишите боту `@BotFather` в Telegram → команда `/newbot` → сохраните выданный токен (`123456:ABC-...`).
2. Зайдите в своего нового бота и нажмите **Start** (`/start`), иначе бот не сможет писать вам первым.
3. Узнайте свой числовой `Chat ID` через `@userinfobot`.
4. Пропишите их в `.env`:
   ```ini
   TELEGRAM_BOT_TOKEN=123456:ABC-DEF...
   TELEGRAM_CHAT_ID=123456789
   ```
5. Перезапустите пул — в логах появится `Telegram alerts enabled`. Все токены маскируются в логах.

---

## 6. Производительность и нагрузочное тестирование

Замеры на Windows 11 (`go1.27.0`, 100 параллельных виртуальных Stratum-майнеров, активны SQLite WAL + RingBuffer + SSE + Prometheus + `--pprof`):

| Метрика | Результат |
|---|---|
| Подключённые воркеры | `100 / 100` (`0` ошибок подключения) |
| Отправлено / Принято / Ошибок | `850 / 850 / 0` (`169.84 shares/sec` при 2 шарах/сек на воркера) |
| Задержка ответа (RTT `p50` / `p95` / `p99` / `max`) | `450µs` / `1.377ms` / `4.004ms` / `19.606ms` |
| Потребление памяти (RSS) | `~21.7 МБ` (`~2.05 МБ` Go heap, `23` горутины) |
| Задержка RPC `getblocktemplate` | `< 5 мс` (`~23 µs` в среднем на локальном MockNode) |

### Как прогнать нагрузочный бенчмарк у себя
```powershell
# Терминал 1: повышаем локальные антифлуд-лимиты для 127.0.0.1 и включаем pprof
go run ./cmd/pool --demo --web 127.0.0.1:18080 --diff 1e-7 --max-conns 1000 --submit-rate 5000 --pprof 127.0.0.1:6060

# Терминал 2: симуляция 500 одновременных майнеров на 20 секунд
go run ./cmd/loadgen --target 127.0.0.1:3333 --workers 500 --duration 20s --rate-per-worker 2 --markdown
```

---

## 7. Тесты и E2E-проверка с настоящей нодой BCHN

Запуск статического анализа и всех тестов с детектором гонок:
```powershell
go vet ./...
go test -count=1 -v -race ./...
```

Полный E2E-тест на Linux с настоящим контейнером `uphold/bitcoin-cash-node` в режиме `-regtest` (намайнивает 501 блок для активации BIP34, затем майнит 2 реальных блока через `bch-solo-pool` + `miner-sim` и проверяет `bitcoin-cli getblock`):
```bash
bash scripts/regtest_e2e.sh
```

---

## 8. Справочник настроек (`.env` и флаги CLI)

| Переменная `.env` | Флаг CLI | По умолчанию | Описание |
|---|---|---|---|
| `BCH_NETWORK` | `--network` | `mainnet` (`regtest` в `--demo`) | `mainnet` \| `testnet4` \| `chipnet` \| `regtest` |
| `PAYOUT_ADDRESS` | `--payout` | *(обязательно)* | CashAddr или Legacy Base58Check адрес выплаты |
| `STRATUM_LISTEN` | `--stratum` | `0.0.0.0:3333` | Адрес TCP-сервера Stratum v1 |
| `WEB_LISTEN` | `--web` | `127.0.0.1:8080` | Адрес веб-дашборда и SSE |
| `METRICS_LISTEN` | `--metrics` | `127.0.0.1:9090` | Адрес метрик Prometheus `/metrics` |
| `PPROF_LISTEN` | `--pprof` | *(выключен)* | Изолированный HTTP-сервер профилирования `pprof` |
| `BCHN_RPC_URL` | `--rpc-url` | *(обязательно без `--demo`)* | URL JSON-RPC ноды BCHN |
| `BCHN_RPC_USER` / `PASS` | `--rpc-user` / `--rpc-pass` | *(пусто)* | Логин и пароль RPC ноды BCHN |
| `BCHN_ZMQ_HASHBLOCK` | `--zmq` | *(опционально)* | ZMQ-поток новых блоков (`tcp://host:28332`) |
| `SQLITE_PATH` | `--sqlite` | `./bch-solo-pool.db` | Путь к базе SQLite (режим WAL) |
| `COINBASE_TAG` | `--tag` | `/bch-solo-pool/` | Подпись в `scriptSig` найденного блока (до 32 байт) |
| `INITIAL_DIFF` | `--diff` | `1` | Начальная сложность шар |
| `MAX_CONNS_PER_IP` | `--max-conns` | `16` | Макс. одновременных подключений с одного IP |
| `SUBMIT_RATE_PER_SEC` | `--submit-rate` | `10` | Лимит `mining.submit` в секунду с одного IP |
| `ALLOW_CIDRS` | `--allow-cidrs` | *(пусто = все)* | Белый список подсетей/IP через запятую |
| `TELEGRAM_BOT_TOKEN` / `CHAT_ID` | — | *(опционально)* | Токен бота и ID чата для уведомлений |
| `WEB_PORT` / `METRICS_PORT` | — *(только Compose)* | `8080` / `9090` | Порты на хосте в `deploy/docker-compose.yml` |

---

## 9. Частые проблемы и решения (FAQ)

- **На Windows ошибка `bind: An attempt was made to access a socket in a way forbidden by its access permissions` на порту `8080`:**  
  Порт `8080` в Windows часто занят службой WinNAT / Hyper-V. Укажите `--web 127.0.0.1:18080` (или `WEB_PORT=18080` в `.env` для Docker Compose).
- **Ошибка `BCHN network mismatch` при запуске:**  
  Сеть вашей ноды (например, `main`) не совпадает с `BCH_NETWORK`. Убедитесь, что `BCH_NETWORK` и `PAYOUT_ADDRESS` соответствуют сети ноды.
- **Ошибка `initial getblocktemplate failed ... downloading blocks`:**  
  Нода BCHN ещё синхронизируется с сетью. Дождитесь `verificationprogress` близкого к `1.0` в `getblockchaininfo`.
- **Майнер не подключается или сразу отключается (`connection rejected by guard`):**  
  Проверьте список `ALLOW_CIDRS` (в нём должен быть внешний IP вашей фермы) или увеличьте `MAX_CONNS_PER_IP` / `SUBMIT_RATE_PER_SEC`, если за одним NAT стоит сразу несколько мощных ASIC.

---

## Лицензия

[MIT](LICENSE)

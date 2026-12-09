# Шпаргалка для собеседований (Go Backend / DevOps / Web3 Infra)

20 реальных вопросов, которые задают тимлиды по проектам уровня `bch-solo-pool`, с точными ответами и привязкой к вашим файлам.

---

## Блок 1. Go, конкурентность и сеть

**1. Как устроен ваш TCP-сервер Stratum и почему вы не пишете в `net.Conn` прямо из функции рассылки нового блока?**
* *Где в коде:* [internal/stratum/session.go](file:///d:/Assic/internal/stratum/session.go), [internal/stratum/server.go](file:///d:/Assic/internal/stratum/server.go)
* *Ответ:* У каждой сессии две горутины: цикл чтения (с `readLineBounded` до 4096 байт и `SetReadDeadline`) и `writeLoop`, читающий из буферизованного канала `sendCh` (`64` сообщения). Это убирает гонки записи в сокет и не даёт одному медленному клиенту заблокировать `broadcastJob` для всех остальных майнеров: при переполнении буфера `enqueue` закрывает только зависшую сессию.

**2. Как вы защитились от атаки Slowloris и OOM на TCP-порту?**
* *Где в коде:* [internal/stratum/session.go](file:///d:/Assic/internal/stratum/session.go) (`readLineBounded`), [internal/guard/guard.go](file:///d:/Assic/internal/guard/guard.go)
* *Ответ:* Обычный `bufio.Reader.ReadString('\n')` без лимита можно переполнить одной строкой на гигабайт без символа `\n`. Наш `readLineBounded` читает кусками через `r.ReadSlice('\n')` и мгновенно рвёт соединение, если суммарная длина превысила `MaxLineBytes = 4096`. Плюс стоят таймауты на чтение/запись, лимит одновременных сокетов на IP (`MaxConnsPerIP`), Token Bucket на `mining.submit`, автобан по страйкам и периодический `Cleanup(idleTTL)` против утечки памяти в map.

**3. Как реализован Token Bucket в `Guard` и почему он потокобезопасен?**
* *Где в коде:* [internal/guard/guard.go](file:///d:/Assic/internal/guard/guard.go)
* *Ответ:* Вместо фоновых таймеров на каждый IP мы лениво доначисляем токены в `AllowSubmit` исходя из прошедшего времени `(now - lastRefill) * rate`, ограничивая сверху `SubmitBurst`. Все обращения к map и полям `ipState` защищены `sync.Mutex`, а нормализация `ip.Unmap()` не даёт обойти лимиты через IPv4-mapped IPv6 (`::ffff:127.0.0.1`).

**4. Почему в `loadgen` вы собираете задержки в массив по воркерам, а не в общий срез под мьютексом?**
* *Где в коде:* [internal/loadgen/loadgen.go](file:///d:/Assic/internal/loadgen/loadgen.go)
* *Ответ:* Общая блокировка внутри нагрузочного клиента искажает замеры `p99` (эффект «наблюдателя»). Каждый виртуальный воркер пишет RTT только в свой `perWorkerLatencies[workerID]`, а слияние и сортировка для `ComputePercentiles` идут один раз после `wg.Wait()`.

**5. Почему `pprof` нельзя просто подключать через `_ "net/http/pprof"` в продакшене?**
* *Где в коде:* [cmd/pool/main.go](file:///d:/Assic/cmd/pool/main.go)
* *Ответ:* Анонимный импорт вешает профилировщик на глобальный `http.DefaultServeMux`. Если где-то поднимется публичный HTTP-сервер с `Handler: nil`, атакующий сможет забирать heap-дампы и вешать сервис CPU-профилированием. Мы передаём явный `http.NewServeMux()` во все серверы, а `pprof` включаем только отдельным флагом `--pprof` на изолированном порту.

**6. Как устроен graceful shutdown всех компонентов?**
* *Где в коде:* [cmd/pool/main.go](file:///d:/Assic/cmd/pool/main.go)
* *Ответ:* Корневой контекст через `signal.NotifyContext(..., os.Interrupt, syscall.SIGTERM)`. При отмене контекста HTTP-серверы корректно завершают активные запросы через `httpSrv.Shutdown(shCtx)`, слушатель Stratum закрывается, горутины чтения/записи завершаются по `wg.Wait()`, асинхронные Telegram-алерты дожидаются по `sink.notifyWG.Wait()`, и только затем закрывается SQLite (`st.Close()`).

---

## Блок 2. Базы данных, метрики и веб-часть

**7. Почему выбрали SQLite без CGO и как избежали `SQLITE_BUSY` при параллельной нагрузке?**
* *Где в коде:* [internal/store/sqlite.go](file:///d:/Assic/internal/store/sqlite.go)
* *Ответ:* Драйвер `modernc.org/sqlite` — это чистый Go без CGO, что сохраняет один статический бинарник и кросс-компиляцию под ARM64/Linux. Чтобы избежать конкуренции писателей и `SQLITE_BUSY`, мы включили режим `WAL`, `busy_timeout(5000)` и выставили `db.SetMaxOpenConns(1)` — `database/sql` сам сериализует записи через одно соединение, а чтение для дашборда быстрое за счёт ring-буферов в памяти.

**8. Зачем нужен `RingBuffer`, если есть таблица `hashrate_buckets` в SQLite?**
* *Где в коде:* [internal/store/ringbuffer.go](file:///d:/Assic/internal/store/ringbuffer.go)
* *Ответ:* Дашборд (SSE каждые 2с) и Prometheus спрашивают скользящие окна `1m`, `5m`, `1h`, `24h` очень часто. `RingBuffer` считает их за `O(1)` без SQL-запросов к диску, при этом на старте приложения прогревается из SQLite (`PreloadMinuteBuckets`), чтобы после рестарта графики за `1h`/`24h` не обнулялись.

**9. Почему вы выбрали Server-Sent Events (SSE), а не WebSocket?**
* *Где в коде:* [internal/web/server.go](file:///d:/Assic/internal/web/server.go), [internal/web/static/app.js](file:///d:/Assic/internal/web/static/app.js)
* *Ответ:* Поток телеметрии односторонний (сервер → браузер). SSE работает поверх обычного HTTP/1.1 и stdlib (`http.Flusher`) без внешних библиотек, умеет автоматический переконнект через `EventSource` и ограничен в коде `maxSSEClients = 64` против исчерпания файловых дескрипторов.

**10. Какие меры безопасности применены во встроенном веб-интерфейсе?**
* *Где в коде:* [internal/web/server.go](file:///d:/Assic/internal/web/server.go), [internal/web/static/app.js](file:///d:/Assic/internal/web/static/app.js)
* *Ответ:* Строгий CSP (`default-src 'self'` без `'unsafe-inline'`), `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, экранирование HTML в именах воркеров при санитайзинге и в JSON, а на фронте — запрет `innerHTML` (включая автотест `TestWebXSSSafeJSONAndNoInnerHTML`).

**11. Почему в `internal/metrics` создан отдельный `prometheus.NewRegistry()` и что вы исправили в гистограмме `GBT`?**
* *Где в коде:* [internal/metrics/metrics.go](file:///d:/Assic/internal/metrics/metrics.go), [cmd/pool/main.go](file:///d:/Assic/cmd/pool/main.go)
* *Ответ:* Свой `Registry` не конфликтует в тестах и не подтягивает лишние глобальные метрики. В гистограмму `bchpool_gbt_latency_seconds` мы намеренно пишем только вызовы с `longPollID == ""`, потому что `longpoll` специально блокируется до появления нового блока и иначе искажает метрику задержки RPC.

**12. Как вы защищаете секреты (`RPC_PASS`, `TELEGRAM_BOT_TOKEN`) от утечек в логах?**
* *Где в коде:* [internal/config/config.go](file:///d:/Assic/internal/config/config.go), [internal/notify/telegram.go](file:///d:/Assic/internal/notify/telegram.go), [internal/rpc/client.go](file:///d:/Assic/internal/rpc/client.go)
* *Ответ:* `Config.RedactedString()` маскирует секреты строкой `[REDACTED]`. В `notify/telegram.go` токен передаётся в пути URL Telegram Bot API, поэтому при сетевой ошибке `sanitizeURLError` распаковывает `*url.Error` и убирает URL, чтобы токен никогда не попал в логи при таймауте или падении DNS.

---

## Блок 3. Блокчейн BCH, Stratum v1 и консенсус

**13. Чем сборка блока Bitcoin Cash отличается от Bitcoin (BTC)?**
* *Где в коде:* [internal/rpc/client.go](file:///d:/Assic/internal/rpc/client.go), [internal/bch/coinbase.go](file:///d:/Assic/internal/bch/coinbase.go), [internal/bch/address.go](file:///d:/Assic/internal/bch/address.go)
* *Ответ:* Четыре главных отличия: (1) в `getblocktemplate` не передаётся `"segwit"`, и в coinbase нет witness commitment; (2) адресация — CashAddr с 40-битной контрольной суммой Polymod и префиксом сети (`bitcoincash:` / `bchreg:`); (3) минимальный размер транзакции в BCH — `65` байт (с мая 2023), что мы гарантируем паддингом coinbase; (4) транзакции в блоке идут в порядке **CTOR** (именно так их отдаёт BCHN), а пересчёт сложности идёт на каждом блоке по алгоритму **ASERT**.

**14. Что сломается на высотах блоков `1..16` в `regtest`, если не знать про минимальную кодировку BIP34?**
* *Где в коде:* [internal/bch/coinbase.go](file:///d:/Assic/internal/bch/coinbase.go) (`EncodeBIP34Height`)
* *Ответ:* В скрипте coinbase числа `1..16` должны кодироваться одним опкодом `OP_1..OP_16` (`0x51..0x60`), а не пушем `01 01`. Иначе нода отклонит блок с `bad-cb-height`. Также если старший бит числа равен `1` (например `128`), нужен нулевой знаковый байт `0x00`, потому что `CScriptNum` знаковый.

**15. Зачем в Stratum v1 перестановка байт `prevhash` по 4-байтным словам?**
* *Где в коде:* [internal/bch/header.go](file:///d:/Assic/internal/bch/header.go) (`FormatStratumPrevHash` / `ParseStratumPrevHash`)
* *Ответ:* Это историческая особенность Stratum v1, связанная с тем, как ранние чипы и драйверы грузили 256-битный `prevhash` в 32-битные регистры SHA-256: 32 байта в display-формате разворачиваются в обратном порядке **по 4-байтным словам**, а затем внутри слова асик интерпретирует endianness.

**16. Как работает `AsicBoost` (`version-rolling` / BIP320) на вашем сервере?**
* *Где в коде:* [internal/stratum/session.go](file:///d:/Assic/internal/stratum/session.go)
* *Ответ:* При подключении майнер через `mining.configure` согласует маску `0x1fffe000` (биты `13..28` поля `nVersion`). В `mining.submit` он присылает `version_bits`, сервер проверяет `(rolledBits &^ vrMask) == 0` и восстанавливает итоговый `Version` заголовка `(job.Version &^ vrMask) | (rolledBits & vrMask)` как для проверки шары, так и для сборки реального блока.

**17. Почему эффективный хешрейт считается по `WorkerDiff`, а не по `ShareDiff`, и почему `WorkerDiff` ограничен `NetworkDiff`?**
* *Где в коде:* [internal/stratum/session.go](file:///d:/Assic/internal/stratum/session.go), [internal/store/ringbuffer.go](file:///d:/Assic/internal/store/ringbuffer.go)
* *Ответ:* `ShareDiff` конкретной шары может случайно оказаться в миллионы раз выше цели и взорвать график. Среднее ожидание хешей на принятую шару заданной сложности равно `WorkerDiff * 2^32`. А при низкой сложности сети (как в `regtest`) `VarDiff` обязан ограничиваться сверху `NetworkDiff`, иначе он задирает `WorkerDiff` выше сложности самого блока и завышает отчётный хешрейт (реальный баг, который мы поймали на живом тесте!).

**18. Почему проверка победы блока делается через `*big.Int`, а не через `shareDiff >= networkDiff`?**
* *Где в коде:* [internal/bch/header.go](file:///d:/Assic/internal/bch/header.go) (`MeetsTarget`)
* *Ответ:* У `float64` всего 53 бита мантиссы, а таргет в Bitcoin/BCH — 256-битное целое. На границе таргета округление `float64` может пропустить валидный блок или отправить невалидный. `HashToBig(hash).Cmp(target) <= 0` даёт побитовую точность.

**19. Зачем одновременно и ZMQ `hashblock`, и HTTP `longpoll` на `getblocktemplate`?**
* *Где в коде:* [internal/rpc/zmq.go](file:///d:/Assic/internal/rpc/zmq.go), [internal/stratum/job.go](file:///d:/Assic/internal/stratum/job.go)
* *Ответ:* ZMQ даёт мгновенное push-уведомление за миллисекунду (снижая риск `orphan`-блоков), а `longpoll` + 30-секундный тикер служат резервным каналом при перезапуске ноды/обрыве ZMQ и подтягивают свежие комиссии из мемпула.

**20. Как вы доказали, что пул реально работает, если у вас нет физического ASIC?**
* *Где в коде:* [internal/rpc/mock.go](file:///d:/Assic/internal/rpc/mock.go), [scripts/regtest_e2e.sh](file:///d:/Assic/scripts/regtest_e2e.sh), [.github/workflows/ci.yml](file:///d:/Assic/.github/workflows/ci.yml)
* *Ответ:* Двумя уровнями: (1) локальный криптографический `MockNode`, проверяющий PoW, `PrevBlock`, `MerkleRoot` и размер coinbase, плюс CPU-эмулятор `miner-sim`; (2) реальный E2E-тест в GitHub Actions, который поднимает официальный контейнер `uphold/bitcoin-cash-node` в `regtest`, намайнивает 501 блок и проверяет через `bitcoin-cli`, что блок, найденный через наш пул, принят нодой и начислил награду на наш CashAddr.

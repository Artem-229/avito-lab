# trip-service

Сервис TripGo ведёт поездки, сохраняет маршрут и запрашивает координаты у устройства через Push Service. HTTP API на `chi`, хранение в PostgreSQL. Лабораторная работа 3.

## Требования

- Go 1.26+
- `tripgoctl` для локального окружения с PostgreSQL
- `make`

## Запуск

```bash
tripgoctl cluster start
tripgoctl environment start  # поднимает PostgreSQL, телеметрию и Push Service
tripgoctl connect            # адреса компонентов

make migrate             # накатить миграции
make run                 # запустить сервис
```

Остальные цели `Makefile`:

| Цель | Что делает |
|---|---|
| `make generate` | генерирует типы и chi-сервер из `contracts/openapi/trip-service.openapi.yaml` |
| `make migrate-down` | откатить последнюю миграцию |
| `make build` | собрать бинарь в `bin/` |
| `make test` | unit-тесты с `-race` и итоговым покрытием |
| `make test-integration` | миграции и интеграционные тесты PostgreSQL; нужен `TEST_DATABASE_URL` |

Для интеграционных тестов задайте `TEST_DATABASE_URL` — адрес тестовой базы PostgreSQL
из окружения `tripgoctl`. Команда применяет миграции к этой базе. Тесты создают записи
со случайными UUID и удаляют свои данные после проверки. Для запуска используется
билд-тег `integration`; обычный `make test` подключения к базе не требует.

## Запуск в Docker

```bash
make migrate        # миграции накатываются с хоста
make docker-build   # образ service:local из deploy/Dockerfile
make docker-run     # берёт .env, адрес бд подменяется на host.docker.internal
curl -i localhost:8080/ready
```

Образ собирается в два этапа: бинарь компилируется в `golang:1.26-alpine`, в
итоговый `scratch` кладётся только статический бинарь. Внутри нет шелла,
пакетного менеджера, исходников и тулчейна. Процесс запускается от пользователя
`65532`, не от root. `.dockerignore` пропускает в контекст сборки только
`go.mod`, `go.sum`, `cmd/` и `internal/`.

Размер итогового образа: **23 МБ** (`docker images trip-service:local`).

## Переменные окружения

Пример лежит в [`.env.example`](.env.example).

| Переменная | Обязательная | По умолчанию | Что задаёт |
|---|---|---|---|
| `HTTP_ADDR` | да | | адрес HTTP-сервера, например `:8080` |
| `LOG_LEVEL` | да | | `debug`, `info`, `warn`, `error` |
| `SHUTDOWN_TIMEOUT` | да | | бюджет на graceful shutdown |
| `HTTP_READ_TIMEOUT` | нет | `10s` | `http.Server.ReadTimeout` |
| `HTTP_READ_HEADER_TIMEOUT` | нет | `5s` | `http.Server.ReadHeaderTimeout` |
| `HTTP_WRITE_TIMEOUT` | нет | `10s` | `http.Server.WriteTimeout` |
| `HTTP_IDLE_TIMEOUT` | нет | `60s` | `http.Server.IdleTimeout` |
| `DATABASE_URL` | да | | строка подключения к PostgreSQL |
| `DATABASE_MAX_CONNS` | да | | максимальный размер пула |
| `DATABASE_MIN_CONNS` | да | | минимальный размер пула |
| `DATABASE_MAX_CONN_LIFETIME` | да | | время жизни соединения |
| `DATABASE_CONNECT_TIMEOUT` | да | | таймаут установки соединения |
| `DATABASE_QUERY_TIMEOUT` | да | | `statement_timeout` для запросов |
| `IDEMPOTENCY_KEY_TTL` | нет | `24h` | сколько живёт ключ идемпотентности |

## Архитектура

### Раскладка пакетов

HTTP и usecase разделены по действиям: `trip/create`, `trip/get`, `trip/finish`.
Интерфейсы зависимостей лежат в `contract.go` у потребителя, конкретные
реализации связывает `internal/container`. Общие преобразования ответа поездки
лежат в `internal/http/trip/convert.go`, запись JSON — в `internal/http/response`,
маппинг ошибок — в `internal/http/domainerror`.

Репозитории разделены по данным: `trip`, `triphistory`, `idempotency`.
Операции с поездкой находятся в отдельных файлах одного пакета `trip`:
они используют общие колонки и преобразование строки БД. Отдельные пакеты
истории и идемпотентности сохраняют существующие границы зависимостей usecase.

Менеджер транзакций лежит в `internal/infra/postgres/transaction`.
Usecase зависит только от интерфейса `Do`, а репозитории вызывают
`transaction.ExtractTx`, чтобы использовать транзакцию из контекста или пул.
Прямой импорт допустим здесь: репозиторий реализует PostgreSQL-хранилище
и уже зависит от pgx. Выделение дополнительного интерфейса доступа к соединению
потребует отдельного изменения конструкторов; для переноса оно не требуется.

### Уровень изоляции

`READ COMMITTED`, задаётся явно при старте транзакции в `TxManager.Do`. Более
строгий уровень не нужен: от гонок защищают ограничения базы и условный `UPDATE`,
а не видимость данных внутри транзакции.

### Менеджер транзакций

`repository.TxManager.Do` открывает транзакцию, кладёт её в `context` и вызывает
`fn`. Если `fn` вернула ошибку или паникнула, делается `ROLLBACK`, иначе
`COMMIT`. Репозитории берут исполнителя через `extractTx`: транзакцию из
контекста, если она есть, иначе пул. Вложенный `Do` видит транзакцию в контексте
и новую не открывает. Юзкейс знает только интерфейс `Do(ctx, fn)`.

Создание поездки пишет в `trips` и `trip_status_history` внутри одного `Do`.

### Одна активная поездка на водителя

Частичный уникальный индекс
`trips_driver_active_uidx ON trips (driver_id) WHERE status = 'active'`. При
параллельных вставках вторая получает `23505`, репозиторий переводит его в
`ErrDriverBusy`, HTTP отдаёт `409 driver_busy`.

### Завершение поездки

`UPDATE ... SET status = 'completed' WHERE id = $1 AND status = 'active'`.
Параллельный `UPDATE` ждёт блокировку строки, после коммита первого перепроверяет
условие и не находит строк. Ноль строк различаем дочитыванием: поездки нет, это
`404`, иначе `409 trip_completed`.

### Валидация запросов

Запросы проверяются по тому же OpenAPI-контракту, из которого сгенерирован код:
middleware `oapi-codegen/nethttp-middleware` проверяет обязательные поля, типы,
диапазоны и лишние поля и отдаёт `400 invalid_request`. В хендлере дополнительно
проверяется, что `user_id` и `driver_id` не нулевые UUID: по схеме нулевой UUID
валиден.

### Идемпотентность создания

Ключ из заголовка `Idempotency-Key` хранится в таблице `idempotency_keys` вместе
с sha256 полей запроса и id созданной поездки. В той же транзакции, что и
создание поездки, выполняется
`INSERT ... ON CONFLICT (key) DO NOTHING`:

- ключ вставился — это первый запрос, создаём поездку, привязываем её к ключу, `201`;
- ключ уже есть, хеш совпал — повтор, отдаём ту же поездку, `200`;
- ключ уже есть, хеш другой — `409 idempotency_conflict`.

Два одновременных запроса с одним ключом: второй `INSERT` ждёт на первичном ключе,
пока первая транзакция не завершится, и затем видит её результат. Если первая
откатилась (например, `driver_busy`), ключ не сохраняется, и второй запрос
выполняется как новый.

Ключ живёт `IDEMPOTENCY_KEY_TTL` (по умолчанию 24 часа). Просроченный ключ
удаляется при следующем обращении к нему и считается новым.

## Проверка лабораторной 2

`make lint` запускает полный набор линтеров курса. `make generate` обновляет OpenAPI и моки.
`make test` запускает unit-тесты с `-race` и печатает покрытие; повторная проверка: `go test -race -count=2 ./...`.
Для интеграционных тестов задайте `TEST_DATABASE_URL` и `TEST_BROKER_BROKERS` и выполните `make test-integration` дважды.
Используйте тестовое окружение. Kafka-тест создаёт и удаляет два временных топика.

Зависимости создаются в `internal/container`. `main` читает конфигурацию и запускает приложение.
Интерфейсы зависимостей объявлены в `contract.go` потребителя: usecase и HTTP-ручки не знают конкретного хранилища.
Домен проверяет данные поездки и переход active -> completed. HTTP и PostgreSQL зависят от домена; обратные импорты запрещает depguard.

Телеметрия находится в `internal/infra/telemetry`: OTel SDK, OTLP-экспорт, инструментация пула через otelpgx и JSON slog.
Для `OTEL_EXPORTER_OTLP_PROTOCOL` поддерживаются `http/protobuf` (по умолчанию) и `grpc`.
Адрес коллектора задаёт `OTEL_EXPORTER_OTLP_ENDPOINT`; sampler — `OTEL_TRACES_SAMPLER` и `OTEL_TRACES_SAMPLER_ARG`.
`OTEL_SERVICE_NAME` и `OTEL_RESOURCE_ATTRIBUTES` задают атрибуты ресурса; безопасный пример находится в `.env.example`.
Экспорт работает асинхронно: недоступный коллектор не останавливает HTTP-запросы.

Порядок middleware: Recover -> Tracing -> Logging -> Metrics -> router.
Логи запросов содержат шаблон маршрута, статус, длительность и trace_id/span_id, тела запросов не записываются.
Бизнес-счётчики увеличиваются после успешного commit; повтор идемпотентного создания их не меняет.
Gauge активных поездок читает актуальное число из PostgreSQL, поэтому корректен после рестарта.

## Опрос устаревших поездок

Сканер → приоритетная очередь → пул воркеров → Push Service.

Сканер читает устаревшие активные поездки порциями. Курсор для следующей
порции — время последней координаты или старта поездки и её UUID. Воркеры
сначала запрашивают координаты по самым давно молчащим поездкам. Сохранение
координаты отменяет ожидающий запрос.

| Переменная | По умолчанию | Назначение |
|---|---|---|
| `POSITION_CHECK_INTERVAL` | `30s` | Период проверки |
| `POSITION_STALE_AFTER` | `60s` | Порог устаревания координаты |
| `POSITION_SCAN_BATCH_SIZE` | `100` | Максимум строк на запрос сканера |
| `POSITION_QUEUE_SIZE` | `100` | Вместимость очереди |
| `POSITION_WORKERS` | `4` | Число воркеров |
| `PUSH_GRPC_ADDR` | из `.env` | gRPC-адрес Push Service |
| `PUSH_REQUEST_TIMEOUT` | `1s` | Таймаут одной попытки |
| `SHUTDOWN_TIMEOUT` | из `.env` | Общий бюджет остановки |

При полной очереди более давно молчащая поездка вытесняет наименее
приоритетную. При равном времени выше приоритет у меньшего UUID. Вытеснение
или отказ в постановке увеличивает `tripgo.stale_checks{result="dropped"}`
и завершает обход до следующего тика.

При остановке сервис дожидается HTTP-запросов, останавливает сканер и даёт
воркерам дочитать очередь в пределах оставшегося бюджета.

### Проверка опроса

Отправку `REQUEST_POSITION` видно в `tripgoctl environment logs push-service`.
Для проверки перегрузки создайте 200 устаревших активных поездок,
задайте `POSITION_QUEUE_SIZE=10` и добавьте задержку заглушке через
`PUSH_ADMIN_URL`. В метриках проверьте рост `dropped` и пределы размера очереди
и числа занятых воркеров. После прогона сбросьте задержку.

В тестовой БД с несколькими тысячами поездок выполните `ANALYZE trips`.
Подставьте время свежести и UUID последней строки предыдущей порции и приложите
вывод в описание PR.

```sql
EXPLAIN (ANALYZE, BUFFERS)
SELECT id, driver_id, COALESCE(last_position_at, started_at)
FROM trips
WHERE status = 'active'
  AND COALESCE(last_position_at, started_at) < statement_timestamp() - interval '60 seconds'
  AND (COALESCE(last_position_at, started_at), id) >
      (TIMESTAMPTZ '2026-09-01 10:00:00+00', UUID '00000000-0000-0000-0000-000000000001')
ORDER BY COALESCE(last_position_at, started_at), id
LIMIT 100;
```

В описание PR также приложите скриншот метрик пула под нагрузкой.


## Лабораторная 4 — gRPC и Kafka

`tripgoctl environment start` и `tripgoctl connect` поднимают сервисы курса и
заполняют `.env`. Для генерации требуется `protoc` в PATH (использовался 33.0).
`make generate` обновляет OpenAPI, protobuf и моки. После `make migrate`
запустите `make run`.

| Переменная | По умолчанию | Назначение |
|---|---|---|
| `GRPC_ADDR` | `:9091` | Адрес сервера gRPC |
| `BROKER_BROKERS` | из `.env` | Адреса брокеров через запятую |
| `BROKER_REQUEST_TIMEOUT` | `2s` | Таймаут исходящих операций с Kafka |
| `TRIP_EVENTS_TOPIC` | `trip.events.v1` | События завершения |
| `TRIP_COMMANDS_TOPIC` | `trip.commands.v1` | Входящие команды |
| `TRIP_COMMANDS_DLQ_TOPIC` | `trip.commands.v1.dlq` | Необработанные команды |
| `CONSUMER_GROUP` | `trip-service` | Группа потребителя |
| `CONSUMER_WORKERS` | `4` | Верхняя граница параллельной обработки |
| `POSITION_STREAM_BUFFER` | `16` | Буфер координат на подписчика |
| `TEST_BROKER_BROKERS` | задаётся для тестов | Брокеры для интеграционного прогона |

`tripgo.trip.v1.TripService` предоставляет `CreateTrip`, `GetTrip`, `FinishTrip`,
`AddPosition`, `ListPositions` и `WatchTripPositions`. Для просмотра методов
работают reflection и `grpcurl -plaintext localhost:9091 list`. Health доступен
через `grpc.health.v1.Health/Check`.

| Ошибка | Код gRPC |
|---|---|
| Некорректный запрос или доменная валидация | `INVALID_ARGUMENT` |
| Поездка отсутствует | `NOT_FOUND` |
| Поездка завершена | `FAILED_PRECONDITION` |
| Водитель занят | `ALREADY_EXISTS` |
| Внутренняя ошибка | `INTERNAL` |

`WatchTripPositions` отдаёт новые сохранённые координаты текущей поездки.
Подписки локальны для процесса. Переполнение буфера завершает стрим с
`RESOURCE_EXHAUSTED`. Сохранение позиции и завершение поездки упорядочены
внутри процесса. Подписки закрываются перед остановкой gRPC-сервера.

Пул воркеров вызывает `PushService/SendPush` с одного соединения. Его интерфейс
запроса координат сохранён. Лог воркера содержит код gRPC при неудаче, а
`rpc.client.duration` размечает вызовы по коду. Push-гейтвей теперь использует gRPC.

| Топик | Ключ | Заголовки |
|---|---|---|
| `trip.events.v1` | `trip_id` | `event_type=trip.completed`, `event_id`, `content-type=application/json` |
| `trip.commands.v1` | `driver_id` | `content-type=application/json` |
| `trip.commands.v1.dlq` | Исходный ключ | Исходные заголовки и `dlq.reason`, `dlq.error`, `dlq.original_topic`, `dlq.original_partition`, `dlq.original_offset`, `dlq.occurred_at` |

В publish и consume переносятся W3C-заголовки трассировки. JSON событий и команд
использует даты RFC 3339 и цену в целых рублях. Отправьте валидную команду через
Redpanda Console, повторите её с тем же `command_id`, затем отправьте битый JSON
и валидную команду после него. В БД должна появиться одна поездка на валидный
`command_id`, в DLQ — битый JSON, лаг группы должен вернуться к нулю.

Consumer обрабатывает сообщения по порядку внутри партиции. Две транзакции с
одинаковым `command_id` сериализуются advisory lock. Поездка, история и запись
inbox коммитятся вместе. Успех, дубль и подтверждённая запись в DLQ позволяют
закоммитить оффсет. Когда сам DLQ недоступен, consumer освобождает партицию
без коммита, и брокер может доставить команду снова после восстановления.
Это сохраняет сообщение, а повторная доставка может повторить DLQ-запись,
если она уже записана, но её подтверждение или коммит оффсета потерялись.

Событие публикуется после коммита завершения поездки. Оно может потеряться
при сбое между коммитом БД и отправкой или при недоступном брокере. Ошибка
отправки фиксируется логом и `tripgo.events.published{result="error"}`;
успешный ответ о завершении поездки сохраняется.

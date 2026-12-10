# Контракт диагностики GLPM

Все маршруты ниже имеют префикс `/v1`. JSON использует UTF-8. Время передаётся по RFC 3339, ответы содержат UTC. Диапазон `{ "from": "...", "to": "..." }` включает `from` и заканчивается перед `to`. Для целых дней консоль преобразует местную полночь первой даты и местную полночь после последней даты в UTC.

## Аутентификация

Запросы используют `Authorization: Bearer <token>`. Сервер выдачи токенов GLPM проверяет учётную запись приложения и подписывает короткоживущий JWT алгоритмом HS256. В подписанной части обязательны `iss`, `aud: "glpm-diagnostics"`, `sub`, `device_id` и `exp`. `sub` соответствует `userId`, `device_id` — стабильный идентификатор экземпляра приложения, который доверенный сервер связывает с учётной записью. `exp` и опциональный `nbf` — Unix timestamp в секундах. Секрет подписи хранится на серверах.

На всех маршрутах приложения дополнительно передавайте заголовок `X-User-Id` со значением `userId`. Сервис сверяет его с подписанным `sub`. При отсутствующем или несовпадающем заголовке он возвращает HTTP 403 `user_header_mismatch`. Этот заголовок связывает контакт приложения с карточкой отслеживания пользователя.

Консоль использует отдельные токены из `OPERATOR_KEYS`, Gradle-плагин — из `CI_KEYS`. Ошибки API возвращаются в виде `{"code":"collection_disabled","message":"…"}`.

## Приложение

### Регистрация и управление

`POST /installations` принимает описание текущей сборки и устройства:

```json
{
  "build": {
    "applicationId": "ru.rcfh.aas",
    "buildId": "release-142-ci-837",
    "variant": "standaloneRelease",
    "versionCode": 142,
    "versionName": "1.42"
  },
  "device": { "manufacturer": "Google", "model": "Pixel 8", "androidVersion": "15" }
}
```

Ответ содержит `installationId`. Новая привязка получает HTTP 201, повтор — HTTP 200 и прежний идентификатор. Привязка определяется подписанными `sub` и `device_id`, а также `applicationId`. При смене аккаунта приложение регистрируется с новым токеном и продолжает буферизацию в отдельной привязке. В каждой записи сохраняется идентификатор привязки, полученный при записи. Буфер и отложенные пачки старого аккаунта остаются в его локальной очереди до подтверждения или истечения хранения.

`GET /installations/{id}/control` возвращает:

```json
{
  "mode": "ACTIVE",
  "revision": 2,
  "expiresAt": "2026-03-22T13:00:00Z",
  "level": "DEBUG",
  "bufferBytes": 8388608,
  "retentionSeconds": 604800,
  "pollAfterSeconds": 900,
  "serverTime": "2026-03-22T12:00:00Z",
  "commands": []
}
```

Команда содержит `commandId`, `installationId`, `range`, `expiresAt` и `types`. Базовая политика — `LOCAL_ONLY`, INFO, 8 МиБ, 7 суток. Для `ACTIVE` обязательна дата истечения. `STOPPED` запрещает запись и выгрузку на клиенте и приём пачек на сервере. По истечении конечной политики действует `STOPPED`. Срок команды ограничен сроком активной политики.

Следующий запрос управления может передавать `appliedRevision` с уже применённой ревизией. Пара `bufferFrom` и `bufferTo` сообщает доступный интервал буфера. Для пустого буфера передайте `bufferEmpty=true`. Если параметры отсутствуют, сервис сохраняет предыдущий отчёт. На устройстве запрос выполняется при выходе на передний план и периодически из WorkManager, с сетевым условием и повтором после сбоя. Приложение применяет ревизии монотонно и учитывает выданный дедлайн при отсутствии сети.

### Пачка и квитанция

`POST /installations/{id}/commands/{commandId}/batches` принимает от 1 до 500 записей, до 4 МиБ JSON. Перед первым чтением буфера по команде клиент фиксирует `upperSequence` и сохраняет его для всех её пачек, включая повторные отправки.

```json
{
  "batchId": "b-142-01",
  "upperSequence": 481,
  "records": [
    {
      "recordId": "r-478",
      "installationId": "fca10233a4b04da1afe306ce8bd54391",
      "sequence": 478,
      "deviceAt": "2026-03-22T10:15:17Z",
      "session": {
        "sessionId": "s-74",
        "kind": "foreground",
        "startedAt": "2026-03-22T10:06:14Z",
        "device": {"manufacturer": "Google", "model": "Pixel 8"}
      },
      "build": {
        "applicationId": "ru.rcfh.aas",
        "buildId": "release-142-ci-837",
        "variant": "standaloneRelease",
        "versionCode": 142,
        "versionName": "1.42"
      },
      "type": "log",
      "log": {"level": "INFO", "tag": "Sync", "message": "Синхронизация завершена"}
    }
  ]
}
```

Последовательность уникальна в привязке и сохраняет порядок при изменении часов устройства. Идентификаторы пачки и записей стабильны. Повтор с изменённым содержимым получает HTTP 409. В сессию входят записи одного варианта сборки из одного процесса. Типы — `foreground`, `background`, `safe_mode`. Возврат из фона в живой процесс сохраняет пользовательский `sessionId`.

Для `type: "event"` передаётся `event` с `name`, положительным `schemaVersion`, опциональным `operationId` и объектом `fields`. Для ВНН связывайте этапы выбора вида ВО, запроса и применения ответа через общий `operationId`. Консоль отображает поля `operationStage`, `outbreakCode`, `vidvoSelected`, `vidvoRequest`, `vidvoResponse`, `applied` и `decision`, а также показывает исходные поля события.

Для `type: "exception"` передаётся `exception` с `type`, `message`, `thread`, `stack`, опциональными массивами `causes` и `suppressed` и снимком `device`. Для JVM-обработки передавайте `stackKind: "jvm"` либо опускайте `stackKind`. Для заведомо читаемого JVM-стека используйте `"plain"`, для нативного — `"native"`.

Сведения об устройстве передаются JSON-объектами:

| Где | Поля |
|---|---|
| При старте процесса в `session.device` | `manufacturer`, `model`, `product`, `cpuArchitecture`, `cpuCores`, `totalRamBytes`, `totalDataBytes`, `androidVersion`, `androidCodename`, `emulator`, `rooted`, `debuggerAttached`. Сведения о сборке находятся в `build`. |
| При исключении в `exception.device` | `batteryLevel`, `chargingState`, `proximityEnabled`, `deviceOrientation`, `uiOrientation`, `usedRamBytes`, `availableRamBytes`, `usedDataBytes`, `availableDataBytes`, `measuredAt`, `foreground`, `processes` с полями `name`, `pid`, `importance`, `main`. |

Для недоступных полей передавайте `null`. Размеры передаются в байтах, время замера — в `measuredAt`. Идентификаторы GLPM для диагностики — `installationId` и `sessionId`.

Успешная запись возвращает объект `{batchId, commandId, acceptedAt, acceptedRecordIds}`. Пачка, связи с командой и квитанция фиксируются в одной транзакции. `GET /installations/{id}/batches/{batchId}/receipt` возвращает ту же квитанцию после обрыва связи и после остановки сбора. Приложение удаляет записи из буфера только по `acceptedRecordIds` или при штатном вытеснении по объёму и сроку хранения.

Если сбор выключен, POST пачки возвращает HTTP 403 `collection_disabled`. При активном сборе закрытая команда возвращает HTTP 410 `command_closed`. Записи с чужой привязкой получают HTTP 403 `binding_mismatch`. Интервал и типы проверяются для каждой записи.

`POST /installations/{id}/commands/{commandId}/result` принимает `{status, range, count, reason}`. `status` принимает `complete`, `partial` или `no_data`. В `count` передаётся число уникальных записей, подтверждённых для команды, включая записи из повторно прочитанных квитанций. В `range` передаётся фактический интервал, включающий все подтверждённые записи. Для `no_data` отправляйте `count: 0` и `range: null`. Поле `reason` опционально. Идентичный повтор итогового отчёта безопасен.

## Консоль и CI

Коллекции оператора возвращают `{items, nextOffset}`. По умолчанию выдаются 50 элементов, допустимый `limit` — от 1 до 100. `nextOffset: null` означает конец выборки.

### Отслеживание по userId

`POST /admin/tracking` принимает `{"userId":"…"}` и возвращает карточку сразу, в том числе когда у пользователя пока нет зарегистрированных устройств. Идентификатор карточки сохраняется при повторном запуске отслеживания. Срок одного запуска — 24 часа.

Каждое устройство указанного пользователя получает команду автоматически при ближайшем `GET /installations/{id}/control`. Первая команда запрашивает логи, события и исключения начиная за 24 часа до создания отслеживания. По мере следующих контактов сервер выдаёт новые команды с более поздней верхней границей. На устройстве одновременно действует одна автоматическая команда, с интервалом выдачи от пяти минут. Число устройств и список записей в консоли обновляются по мере регистрации и поступления данных.

Можно остановить отслеживание всей карточки либо установить ручную политику отдельному устройству и тем самым исключить его из текущего запуска. Остановка по карточке отзывает автоматические команды и отключает политики, которые этот запуск включил. Ручные команды под отдельной активной политикой продолжают выполняться.

| Метод и маршрут | Назначение |
|---|---|
| POST /admin/tracking | Начать или возобновить отслеживание по `userId`. |
| GET /admin/tracking | Карточки с количеством устройств и записей, временем последней связи и статусом. |
| GET /admin/tracking/{trackingId} | Состояние одной карточки. |
| GET /admin/tracking/{trackingId}/installations | Установки пользователя. |
| GET /admin/tracking/{trackingId}/records | Логи и исключения всех его установок, по времени получения. |
| POST /admin/tracking/{trackingId}/stop | Остановить отслеживание. Карточка и полученные данные сохраняются. |

### Установки и сборки

| Метод и маршрут | Входные параметры |
|---|---|
| GET /admin/installations | Точный `userId`. |
| GET /admin/installations/{id} | Карточка с актуальной политикой, последней подтверждённой политикой и отчётом о буфере. |
| PUT /admin/installations/{id}/policy | `mode`, `expiresAt` для `ACTIVE`, опционально `level`, `bufferBytes`, `retentionSeconds`. |
| POST /admin/installations/{id}/commands | `from`, `to`, `expiresAt`, `types`. Возвращает HTTP 201 и команду. |
| GET /admin/installations/{id}/commands | История команд. |
| GET /admin/commands/{commandId} | Счётчик записей, последний отчёт буфера и доступная часть периода. |
| GET /admin/installations/{id}/sessions | Фильтры `kind`, `buildId`, `from`, `to`. |
| GET /admin/installations/{id}/records | Фильтры `type` (через запятую), `sessionId`, `recordId`, `tag`, `level`, `eventName`, `operationId`, `buildId`, `q`, `from`, `to`, `beforeSequence`, `afterSequence`. Для прямого порядка по номеру `order=asc`. |
| GET /admin/installations/{id}/audit | История изменений политики и запросов. |
| GET /admin/builds | Точные фильтры `versionCode`, `buildId`, `applicationId`. |

`PUT /builds/{buildId}/mapping` принимает необработанные байты `mapping.txt` (до 64 МиБ). Метаданные передаются заголовками `X-Application-Id`, `X-Build-Variant`, `X-Version-Code`, `X-Version-Name` и `X-Mapping-Sha256` (64 шестнадцатеричных символа). `buildId` должен совпадать с идентификатором в APK. Повтор с прежними метаданными и байтами возвращает 200. Другой маппинг для того же `(applicationId, buildId)` получает 409. Публикация APK может продолжаться после HTTP 200.

Статусы Retrace — `pending`, `mapping_missing`, `deobfuscated`, `failed`, `not_required`. В представлении записи `exception.stack` содержит оригинал, `restoredStack` — результат R8. Загрузка маппинга возвращает ожидающие исключения этой сборки в очередь.

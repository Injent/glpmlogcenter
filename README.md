# Log-центр

Go-сервис и Vue-консоль для выгрузки логов, событий и исключений. В разделе «Отслеживание» оператор вводит `userId` и сразу получает карточку. При обращении приложения она пополняется устройствами и выгруженными записями. Дату начала выгрузки и период отправки можно задать при создании отслеживания или изменить по значку карандаша. При остановке отслеживания полученные данные сохраняются.

## Запуск

Нужны Go 1.25+, C-компилятор для сборки с SQLite и Node.js 22.12+ (LTS). Для первого запуска автоматического восстановления стеков нужен доступ к Google Maven и, если нет Java, к GitHub Releases.

```sh
npm --prefix web ci
npm --prefix web run build
go build -o bin/logcenter ./cmd/logcenter
```

Задайте секреты перед запуском. Например, для локальной разработки с новыми случайными ключами:

```sh
export APP_SIGNING_KEY="$(openssl rand -hex 32)"
export OPERATOR_TOKEN="$(openssl rand -hex 32)"
export OPERATOR_KEYS="$(printf '{"local-operator":"%s"}' "$OPERATOR_TOKEN")"
export CI_KEYS="$(printf '{"local-ci":"%s"}' "$(openssl rand -hex 32)")"
./bin/logcenter
```

Для входа в консоль используйте `OPERATOR_TOKEN`. Браузер сохраняет сессию между запусками, кнопка «Выйти» завершает её на сервере. Команда `npm --prefix web run dev` запускает разработческий сервер Vue с проксированием API в Go на порт 8080. [Открыть локальную консоль](http://127.0.0.1:8080)

Консоль использует Web Components M3E с плотностью `-3`. Google Sans и Material Symbols входят в локальную сборку. [Документация M3E для Vue](https://matraic.github.io/m3e/#/frameworks/vue.html)

| Переменная | Назначение |
|---|---|
| `LISTEN_ADDR` | HTTP-адрес. По умолчанию `127.0.0.1:8080`. Для удалённого доступа используйте HTTPS на прокси. |
| `APP_TOKEN_ISSUER` | Ожидаемый `iss` токена приложения. По умолчанию `glpm`. |
| `APP_SIGNING_KEY` | Общий секрет между сервисом и доверенным сервером авторизации GLPM, минимум 32 байта. |
| `OPERATOR_KEYS`, `CI_KEYS` | JSON-объекты с именами и разными токенами длиной от 32 символов. Имя оператора попадает в журнал действий. |
| `DATABASE_URL` | DSN PostgreSQL. При пустом значении используется SQLite. |
| `SQLITE_PATH` | Файл SQLite. По умолчанию `data/logcenter.db`. |
| `WEB_DIR` | Путь к внешней сборке консоли для разработки. По умолчанию Go встраивает `web/dist` в бинарник через `go:embed`. |
| `RETRACE_BIN` | Путь к исполняемому `retrace` из Android SDK. |
| `JAVA_HOME` | Каталог установленной Java. При отсутствии или несовместимости сервис скачает JRE. |
| `JAVA_BIN` | Явный путь к Java, имеет приоритет над `JAVA_HOME`. |
| `RETRACE_JAR`, `RETRACE_JAR_SHA256` | Свой R8 JAR и ожидаемый SHA-256 в hex. Без хеша допускается только штатный JAR. |

Для PostgreSQL создайте пустую базу и задайте `DATABASE_URL`, например `postgres://logcenter@localhost:5432/logcenter?sslmode=verify-full`. При старте Go создаёт таблицы в выбранной схеме. У учётной записи должно быть право создания таблиц в этой схеме. Состояние базы проверяется через `GET /healthz`.

### Автоматическая установка Retrace

По умолчанию Go-сервис в фоне загружает R8 9.6.1 из Google Maven. Затем запускает Retrace на пробном стеке с известным маппингом. Если Java отсутствует или не справляется с проверкой, сервис скачивает Eclipse Temurin JRE 21.0.13.1+2 для Linux или macOS (amd64 и arm64). На других платформах укажите рабочую Java вручную.

При каждом запуске сервис проверяет SHA-256 JAR и используемого архива JRE по значениям из [кода загрузчика](cmd/logcenter/retrace.go). Повреждённые файлы загружаются заново. Кэш расположен в каталоге `retrace` рядом с `SQLITE_PATH`, в Docker — в томе данных. JRE распаковывается из проверенного архива в отдельный каталог на время работы процесса. При недоступности сети сервис принимает логи, сохраняет очередь и повторяет подготовку через минуту.

Если задан доверенный `RETRACE_BIN`, сервис проверяет его пробным запуском. Для локальной конфигурации можно указать `RETRACE_BIN` либо `RETRACE_JAR`, `RETRACE_JAR_SHA256` и `JAVA_BIN` в `data/local-credentials.json`. Для собственного JAR задайте хеш, полученный из доверенного источника. При несовпадении сервис переходит на штатный R8. [Документация Android Retrace](https://developer.android.com/tools/retrace)

## Подключение Android-проекта

Плагину `io.github.injent.logcenter` нужен Gradle 9+. Библиотека `logcenter-android` поддерживает устройства с Android API 23+. Плагин добавляет метаданные сборки в `assets/logcenter/build.properties` и регистрирует маппинг R8. Библиотека читает эти метаданные при запуске.

### Каталог версий

Добавьте в соответствующие секции `gradle/libs.versions.toml` следующие объявления для обоих вариантов подключения.

```toml
[versions]
logcenter = "1.0.1"

[libraries]
logcenter-android = { module = "io.github.injent:logcenter-android", version.ref = "logcenter" }

[plugins]
logcenter = { id = "io.github.injent.logcenter", version.ref = "logcenter" }
```

### Переносимый комплект для libs/

В Android Studio откройте Android-проект Logcenter и запустите конфигурацию **Logcenter Export**. В терминале ей соответствует команда `./gradlew packageLogcenter`. Она создаёт папку `libs/logcenter/` и архив `build/distributions/logcenter-libs.zip`. Для экспорта не нужны запущенный Go-сервис или публикация в Maven Local.

Распакуйте архив в `libs/` в корне целевого проекта. Должен получиться путь `libs/logcenter/io/github/injent/`. Сохраняйте структуру папок. Комплект содержит release AAR, исходники SDK, JAR плагина, его маркер и метаданные зависимостей. Для получения внешних зависимостей Gradle использует Google Maven и Maven Central либо свой кэш.

В `settings.gradle.kts` подключите локальный репозиторий в обоих существующих блоках.

```kotlin
pluginManagement {
    repositories {
        maven { url = uri("libs/logcenter") }
        google()
        mavenCentral()
        gradlePluginPortal()
    }
}

dependencyResolutionManagement {
    repositories {
        maven { url = uri("libs/logcenter") }
        google()
        mavenCentral()
    }
}
```

В модуле приложения с `com.android.application` добавьте в `build.gradle.kts` следующие объявления.

```kotlin
plugins {
    alias(libs.plugins.logcenter)
}

dependencies {
    implementation(libs.logcenter.android)
}
```

Укажите параметры из раздела «Настройка адреса и ключей» ниже и выполните Gradle Sync.

Для проверки в самом Android-проекте Logcenter после экспорта запустите **Logcenter Demo from libs** или `./gradlew -PuseLocalLogcenter=true :app:assembleDebug`. В этом режиме Gradle исключает исходники плагина и библиотеки и получает обе зависимости только из папки `libs/logcenter/`. Для регистрации маппинга демо нужен доступ к локальному серверу. Обычная конфигурация **Logcenter Test** продолжает использовать исходники.

### Установка через Maven Local

Для сборки Android-компонентов Logcenter из исходников установите Android SDK API 37. Сборка исходников настроена на JDK 25. Запустите публикацию из корня **Android-проекта Logcenter**, где находятся модули `logcenter-gradle` и `logcenter-android`.

```sh
./gradlew :logcenter-gradle:publishToMavenLocal :logcenter-android:publishToMavenLocal
```

В `settings.gradle.kts` подключаемого приложения добавьте `mavenLocal()` в оба существующих блока репозиториев.

```kotlin
pluginManagement {
    repositories {
        mavenLocal()
        google()
        mavenCentral()
        gradlePluginPortal()
    }
}

dependencyResolutionManagement {
    repositories {
        mavenLocal()
        google()
        mavenCentral()
    }
}
```

В `app/build.gradle.kts` добавьте плагин в модуль с `com.android.application` и подключите библиотеку.

```kotlin
plugins {
    alias(libs.plugins.logcenter)
}

dependencies {
    implementation(libs.logcenter.android)
}
```

Если CI использует чистый Gradle-раннер, опубликуйте оба артефакта на нём перед сборкой приложения или подключите Maven-репозиторий, в котором они опубликованы.

### Настройка адреса и ключей

Выберите проект в консоли и откройте «Настройки». В модуле приложения задайте пять параметров. Укажите адрес без суффикса `/v1` и относительное имя каталога внутри `noBackupFilesDir`.

```kotlin
logcenter {
    serviceUrl.set("https://logcenter.example.org")
    projectId.set("project-id")
    logsAccessKey.set(providers.environmentVariable("LOGCENTER_LOGS_KEY"))
    mappingAccessKey.set(providers.environmentVariable("LOGCENTER_MAPPING_KEY"))
    storageDirectory.set("logcenter")
}
```

Ключ логов попадает в APK и доступен владельцу устройства. Ключ маппингов нужен только Gradle. Для рабочих сборок храните его в секретах CI.

### Публикация маппинга R8

С версии 1.0.1 Gradle-плагин отправляет gzip с SHA-256 исходного файла. Обновите сервер перед плагином. Исходный маппинг может занимать до 256 МиБ, HTTP-запрос — до 64 МиБ. Сервис хранит сжатые файлы для пяти последних регистраций в каждом проекте. Одинаковые маппинги занимают место один раз. При обновлении этот лимит применяется и к старым данным. Подробнее в [описании протокола](docs/protocol.md#хранение-маппингов).

Retrace временно распаковывает файл в `/tmp`. Если место закончилось, он повторяет распаковку в каталоге кэша Retrace. После обработки временные файлы удаляются.

Для вариантов с минификацией задача `assemble<Variant>` автоматически загружает маппинг R8. Сервис должен быть доступен во время сборки. Можно запустить загрузку отдельно.

```sh
./gradlew :app:uploadReleaseLogcenterMapping
```

Если APK публикует отдельная задача, свяжите её с выгрузкой через `publishWithMapping` в `app/build.gradle.kts`. В GLPM это задача `uploadStandaloneRelease`.

```kotlin
logcenter {
    publishWithMapping("standaloneRelease", "uploadStandaloneRelease")
}
```

Теперь `./gradlew :app:uploadStandaloneRelease` сначала собирает APK и регистрирует маппинг этого же варианта. Публикация продолжится после ответа HTTP 200. При повторной регистрации того же APK и маппинга используйте исходный `buildId`. Для новой сборки или другого варианта нужен новый ID. По умолчанию плагин генерирует UUID.

### Запуск Android-библиотеки

Jetpack App Startup инициализирует SDK в процессе приложения. После входа укажите идентификатор пользователя. При выходе вызовите `LogCenter.setUserId(null)`.

```kotlin
import io.github.injent.LogCenter
import io.github.injent.LogLevel

LogCenter.setLogsSizeLimits(16L * 1024 * 1024) // необязательно, 16 МиБ
LogCenter.setUserId(currentUserId)
LogCenter.log("Синхронизация запущена") // LogLevel.Info
LogCenter.log("Связь нестабильна", LogLevel.Warning)
LogCenter.logEvent("sync_started", mapOf("source" to "button"))
LogCenter.recordException(error, mapOf("retry" to false))
LogCenter.sendLogs() // запросить отправку в фоновом потоке
```

Для `logEvent(name)` и `recordException(error)` карту параметров можно опустить. В консоли параметры открываются по значку информации.

**Хранение на Android.** SDK использует logback-android. `AsyncAppender` передаёт записи фоновому потоку. Значение `true` означает, что SDK принял запись в очередь. При заполнении очереди (512 элементов или 4 МиБ текста) метод вернёт `false`. При аварийном завершении процесса часть очереди может не попасть на диск.

`LogCenter.setLogsSizeLimits(bytes: Long)` задаёт бюджет файлов на каждого пользователя на время жизни процесса. Вызывайте метод при старте приложения. По умолчанию бюджет равен 8 МиБ. В каталоге пользователя хранится текстовый `current.log`. Каждая строка содержит последовательный номер, время в миллисекундах Unix и JSON. Уровни `LogLevel.Info` и `LogLevel.Warning` хранятся как `I` и `W`. Для ошибок вызывайте `recordException(error)`. События и исключения сохраняют структуру данных и дополнительные поля.

После достижения четверти бюджета (по умолчанию 2 МиБ) `SizeBasedTriggeringPolicy` запускает ротацию. `FixedWindowRollingPolicy` сжимает закрытый файл в `history.1.log.gz`. SDK оставляет до 20 архивов, учитывает их сжатый размер и удаляет самые старые файлы целиком. Служебные файлы и временное место во время сжатия в бюджет не входят. Одна запись больше 384 КиБ или всего бюджета отклоняется.

После подтверждения сервером SDK сохраняет диапазоны принятых номеров отдельно. Подтверждённые записи не отправляются повторно и физически остаются до удаления файла. При неизменной дате SDK продолжает чтение с последней позиции. После ротации, перезапуска или изменения даты он сверяет файлы с подтверждениями. Срок для выгрузки по умолчанию составляет 7 суток. При обновлении со старой версии SDK однократно читает прежний SQLite-буфер и переносит данные. Исходная база остаётся на устройстве для восстановления и не входит в файловый лимит.

**Выгрузка.** Добавьте пользователя в «Отслеживание». По умолчанию берутся последние 24 часа до создания отслеживания и последующие записи. Интервал по умолчанию 60 секунд, допустимы значения от 1 до 86400 секунд. Дата и время в консоли локальные, нижняя граница включается. Более ранние записи остаются в буфере, пока позволяют срок хранения и лимит.

SDK запрашивает политику при входе, если нет сохранённого разрешения, и раз в минуту во время ожидания. При активной политике отдельного опроса нет. Отправка идёт в одном фоновом потоке, пока жив процесс приложения. Даже при пустом буфере SDK отправляет версию политики. При HTTP 409 он применяет изменения из ответа и заново отбирает записи. При остановке возвращается в режим ожидания. `sendLogs()` инициирует внеочередную попытку с теми же ограничениями.

## Автодеплой через GitHub Actions

[Инструкция по деплою](deploy/README.md) описывает переменные и секреты репозитория
и однократную установку на сервере. Используется существующий
`glpm_workspace` с отдельными ограниченными ключами для БД и обновления приложения.
Rootless Podman запускает только образ LogCenter по SHA256; произвольная SSH-оболочка
и rootful Docker не нужны. Пароль БД и ключи приложения хранятся на сервере.

Тесты SQLite/PostgreSQL, проверки ограничений деплоя и сборка консоли проходят перед
публикацией. После push в `main` workflow публикует образ в GHCR и
обновляет сервис. Неудачный запуск возвращает предыдущий образ.

Для локальной проверки по-прежнему можно использовать Compose:

```sh
docker build -t logcenter:local .
docker compose up -d --wait
curl -fsS http://127.0.0.1:8080/healthz
```

## Проверки

[Контракт API](docs/protocol.md) содержит форматы токена приложения, политики, записей, квитанций и запроса из Gradle-плагина.

```sh
npm --prefix web ci
npm --prefix web run build
go test ./...
go vet ./...
```

Тесты на SQLite покрывают отслеживание до регистрации устройств, незавершённую доставку, остановку во время передачи, дедупликацию, изоляцию аккаунтов и позднюю регистрацию маппинга. Для тех же сценариев на PostgreSQL задайте `TEST_DATABASE_URL` для тестовой базы с правом создавать схемы. Чтобы сценарий запустил настоящий R8 Retrace, задайте `TEST_RETRACE_JAR` абсолютным путём к JAR и добавьте Java в `PATH`.

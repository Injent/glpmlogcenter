# Диагностика GLPM

Go-сервис и Vue-консоль для выгрузки логов, событий и исключений. В разделе «Отслеживание» оператор вводит `userId` и сразу получает карточку. При обращении приложения она пополняется устройствами и выгруженными записями. Для отдельной установки оператор может задать срок диагностики, запросить свой диапазон и просмотреть записи по сессиям. Остановка закрывает приём пачек, сохраняя выданные квитанции. Сбор, хранение локального буфера и публикация маппинга выполняются внешними компонентами GLPM.

## Запуск

Нужны Go 1.25+, C-компилятор для сборки с SQLite и Node.js 22.12+ (LTS). Для восстановления стеков дополнительно нужен R8 Retrace.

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

Консоль доступна на [127.0.0.1:8080](http://127.0.0.1:8080). Для входа используется значение `OPERATOR_TOKEN`. Команда `npm --prefix web run dev` запускает разработческий сервер Vue с проксированием API в Go на порт 8080.

| Переменная | Назначение |
|---|---|
| `LISTEN_ADDR` | HTTP-адрес. По умолчанию `127.0.0.1:8080`. Для удалённого доступа используйте HTTPS на прокси. |
| `APP_TOKEN_ISSUER` | Ожидаемый `iss` токена приложения. По умолчанию `glpm`. |
| `APP_SIGNING_KEY` | Общий секрет между сервисом и доверенным сервером авторизации GLPM, минимум 32 байта. |
| `OPERATOR_KEYS`, `CI_KEYS` | JSON-объекты с именами и разными токенами длиной от 32 символов. Имя оператора попадает в журнал действий. |
| `DATABASE_URL` | DSN PostgreSQL. При пустом значении используется SQLite. |
| `SQLITE_PATH` | Файл SQLite. По умолчанию `data/logcenter.db`. |
| `WEB_DIR` | Каталог собранной консоли. По умолчанию `web/dist`. |
| `RETRACE_BIN` | Путь к исполняемому `retrace` из Android SDK. |
| `RETRACE_JAR`, `JAVA_BIN` | Альтернатива `RETRACE_BIN`: путь к R8 JAR и Java. По умолчанию Java берётся из `PATH`. |

Для PostgreSQL создайте пустую базу и задайте `DATABASE_URL`, например `postgres://logcenter@localhost:5432/logcenter?sslmode=verify-full`. При старте Go создаёт таблицы в выбранной схеме. У учётной записи должно быть право создания таблиц в этой схеме. Состояние базы проверяется через `GET /healthz`.

Для Retrace укажите R8, совместимый с версией маппинга в публикуемых сборках. Фоновая очередь хранится в базе. При загрузке маппинга ожидающие стеки достраиваются по ключу `(applicationId, buildId)`. Без настроенного Retrace записи с загруженным маппингом остаются в очереди. Нативные стеки сохраняются в исходном виде. [Документация Android Retrace](https://developer.android.com/tools/retrace)

## Автодеплой через GitHub Actions

После push в основную ветку [workflow](.github/workflows/deploy.yml) собирает образ для Linux `amd64` и `arm64`, публикует его в GitHub Container Registry и запускает эту версию на сервере по SSH. Деплой также можно запустить вручную из вкладки **Actions** для основной ветки. Задача завершается успешно, когда приложение отвечает на `/healthz`.

1. Установите на сервер Docker Engine с плагином Docker Compose, который поддерживает `up --wait`. Пользователь деплоя должен иметь право запускать Docker без `sudo`. Добавьте публичный SSH-ключ в его `~/.ssh/authorized_keys` и обеспечьте доступ к SSH с GitHub-hosted runner.
2. В репозитории GitHub откройте **Settings → Secrets and variables → Actions** и добавьте следующие **Secrets** и **Variables**.
3. Отправьте файлы деплоя в основную ветку. Результат первого запуска появится во вкладке **Actions**.

| Тип | Имя | Значение |
|---|---|---|
| Secret | `DEPLOY_SSH_KEY` | Приватный ключ пользователя деплоя без парольной фразы. |
| Secret | `DEPLOY_KNOWN_HOSTS` | Строка `known_hosts` для адреса и порта сервера. Сверьте отпечаток ключа с отпечатком на сервере. Для нестандартного порта используется форма `[host]:port`. |
| Secret | `APP_SIGNING_KEY` | Ключ, которым сервер авторизации GLPM подписывает токены приложения. |
| Secret | `OPERATOR_KEYS` | JSON-объект вида `{"operator":"<токен оператора>"}`. |
| Secret | `CI_KEYS` | JSON-объект вида `{"ci":"<токен CI>"}`. |
| Secret | `DATABASE_URL` | Необязательный DSN доступного из контейнера PostgreSQL. При пустом значении включается SQLite. |
| Variable | `DEPLOY_HOST` | IP-адрес или имя сервера. |
| Variable | `DEPLOY_USER` | Имя пользователя SSH. |
| Variable | `DEPLOY_PORT` | Порт SSH, по умолчанию `22`. |
| Variable | `LOGCENTER_PORT` | Локальный порт HTTP на сервере, по умолчанию `8080`. |
| Variable | `APP_TOKEN_ISSUER` | Ожидаемый `iss` токена приложения, по умолчанию `glpm`. |

Workflow берёт секреты приложения из GitHub Actions, передаёт их по SSH и задаёт как переменные окружения контейнера. Для публикации и скачивания образа используется `GITHUB_TOKEN`. Если пакет GHCR уже существует, проверьте доступ репозитория в **Package settings → Manage Actions access**. [Документация GitHub Packages](https://docs.github.com/en/packages/managing-github-packages-using-github-actions-workflows/publishing-and-installing-a-package-with-github-actions)

На сервере Compose привязывает HTTP к `127.0.0.1`. Для доступа извне направьте HTTPS-прокси на `127.0.0.1:8080` или на порт из `LOGCENTER_PORT`. SQLite хранится в томе `logcenter_data` и сохраняется при обновлении контейнера. Сборка включает Go-сервис и Vue-консоль. Для восстановления стеков настройте R8 Retrace отдельно.

Для локальной проверки задайте секреты из раздела «Запуск», соберите образ и запустите Compose.

```sh
docker build -t logcenter:local .
docker compose up -d --wait
curl -fsS http://127.0.0.1:8080/healthz
```

## Интеграция и проверки

[Контракт API](docs/protocol.md) содержит форматы токена приложения, политики, записей, квитанций и запроса из Gradle-плагина.

```sh
go test ./...
go vet ./...
npm --prefix web run build
```

Тесты на SQLite покрывают отслеживание до регистрации устройств, незавершённую доставку, остановку во время передачи, дедупликацию, изоляцию аккаунтов и позднюю регистрацию маппинга. Для тех же сценариев на PostgreSQL задайте `TEST_DATABASE_URL` для тестовой базы с правом создавать схемы. Чтобы сценарий запустил настоящий R8 Retrace, задайте `TEST_RETRACE_JAR` абсолютным путём к JAR и добавьте Java в `PATH`.

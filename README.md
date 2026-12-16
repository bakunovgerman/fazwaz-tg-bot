# Telegram-витрина аренды FazWaz

Клиентский бот показывает русский каталог аренды на Пхукете. Отдельный бот отправляет заявки менеджерам из списка в локальном конфиге. Оба бота работают в одном процессе Go и обращаются к существующему API по loopback.

Для запуска нужны Go 1.26 для сборки, работающий `fazwaz-backend` с миграцией 0003, доступ к каталогу фотографий и утилита `dwebp`. Скопируйте `bot.example.json` в `bot.json`, заполните его и запустите приложение:

```sh
cp bot.example.json bot.json
chmod 600 bot.json
go run . -config bot.json
```

| Поле | Значение |
| --- | --- |
| `client_bot_token` | Токен клиентского бота |
| `manager_bot_token` | Токен отдельного бота менеджеров |
| `manager_ids` | Числовые Telegram ID менеджеров |
| `backend_url` | Адрес API на loopback |
| `images_root` | Каталог фотографий, указанный для API |
| `state_db` | Путь к локальной SQLite очереди заявок. По умолчанию `bot-state.db` в рабочем каталоге, а под systemd в `StateDirectory`. |
| `welcome_message` | Приветствие в главном меню клиентского бота. Если поле пустое или отсутствует, используется текст по умолчанию. |

Каждый менеджер один раз открывает внутренний бот и отправляет `/start`. Для атрибуции можно использовать ссылку вида `https://t.me/USERNAME_БОТА?start=source1`. Даты вводятся в формате `ДД.ММ.ГГГГ`, дата заезда проверяется по времени Пхукета.

Шаги диалога хранятся в памяти. После ввода даты выезда или срока аренды бот сразу записывает заявку в локальную очередь SQLite и подтверждает получение обновления Telegram. После перезапуска очередь продолжает отправку с тем же `submission_key`. Номер заявки виден менеджерам в их боте. Команды `/menu` и `/start` открывают главное меню.

Backend сохраняет заявку и задания для всех настроенных менеджеров одной транзакцией. Бот ведёт доставку в фоне, повторяет временные ошибки с ограниченной паузой и ждёт как минимум `retry_after` при Telegram 429. При потере ответа Telegram менеджер может получить повтор с тем же номером заявки. SQL для проверки статуса и повторной постановки после постоянного отказа есть в [README backend](../fazwaz-backend/README.md). Запускайте один экземпляр бота для этой очереди.

Аналитика повторяет временный сбой до двух раз после первой попытки, используя тот же Telegram `update_id`. Событие может пропасть при остановке процесса после подтверждения update или при более длительном отказе записи. Журнал показывает `event.record_failed`, `client.register_failed` и `update.queue_full`. При аварийной остановке можно сверить `update.received` с `update.processed`. Для числа сохранённых заявок используется `rental_requests`.

Результаты поиска показываются по пять объявлений на страницу. Кнопка «Подробнее» находится под описанием объявления. Минимальный и максимальный бюджет вводятся целым числом в рублях за месяц, без пробелов и знака валюты, например `75000`. При открытии подробной карточки бот показывает «Загружаем объявление…» и подготавливает до десяти фотографий. Для всего процесса выделено до трёх декодеров и до четырёх одновременно подготавливаемых или отправляемых наборов фото. В выдаче один набор содержит пять карточек до пяти фото каждая. Размер подготовленного JPEG ограничен 512 КиБ. При сбое или истечении бюджета времени бот показывает текст и доступные фотографии отдельными сообщениями. Текст приветствия задаётся в поле `welcome_message` файла `bot.json`; после изменения настроек перезапустите бота.

## Обновление backend на VPS

Команды предполагают, что на сервере уже установлен `fazwaz-api.service` и используются стандартные пути `/srv/fazwaz`. Узнайте архитектуру командой `ssh ADMIN@VPS 'uname -m'`. В примерах замените `ADMIN@VPS` на ваш SSH-адрес и задайте `GOARCH=amd64` для `x86_64` или `GOARCH=arm64` для `aarch64`.

На компьютере с исходниками:

```sh
cd /Users/germanbakunov/Desktop/Projects/fazwaz-backend
mkdir -p bin
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/fazwaz-api ./cmd/api
scp bin/fazwaz-api ADMIN@VPS:/tmp/fazwaz-api.new
ssh ADMIN@VPS
```

На VPS выясните фактические пути аналитики и бинарника командой `sudo systemctl cat fazwaz-api`. Если unit использует `/etc/fazwaz/api.env`, проверьте заданный там `FAZWAZ_ANALYTICS_DB`. Подставьте фактические пути в блок ниже. Для резервной копии нужна утилита `sqlite3`.

```sh
analytics_db=/srv/fazwaz/db/analytics.db
api_bin=/srv/fazwaz/bin/fazwaz-api
backup_stamp="$(date +%Y%m%d-%H%M%S)"

sudo -u fazwaz test -f "$analytics_db" &&
sudo -u fazwaz sqlite3 "$analytics_db" ".backup '${analytics_db}.pre-bot-${backup_stamp}'" &&
sudo cp -p "$api_bin" "${api_bin}.pre-bot-${backup_stamp}" &&
sudo install -o root -g fazwaz -m 750 /tmp/fazwaz-api.new "${api_bin}.new" &&
sudo mv "${api_bin}.new" "$api_bin" &&
sudo systemctl restart fazwaz-api
```

При старте API применяет встроенную миграцию. Проверьте статус, журнал и ответ:

```sh
sudo systemctl status fazwaz-api --no-pager
sudo journalctl -u fazwaz-api -n 50 --no-pager
curl -fsS http://127.0.0.1:8080/health
curl -fsS 'http://127.0.0.1:8080/api/v1/listings?page_size=1'
```

Для отката до запуска бота остановите API. Сохраните текущее состояние SQLite через `.backup`, затем восстановите резервную копию до обновления с помощью `.restore` и верните прежний бинарник. Прежний API ожидает предыдущую версию схемы. Если бот уже принимал заявки, оставьте отдельную копию новой базы, чтобы сохранить эти записи.

```sh
sudo systemctl stop fazwaz-api
sudo -u fazwaz sqlite3 "$analytics_db" ".backup '${analytics_db}.before-rollback-${backup_stamp}'" &&
sudo -u fazwaz sqlite3 "$analytics_db" ".restore '${analytics_db}.pre-bot-${backup_stamp}'" &&
sudo install -o root -g fazwaz -m 750 "${api_bin}.pre-bot-${backup_stamp}" "$api_bin" &&
sudo systemctl start fazwaz-api
```

## Развёртывание Telegram-бота на VPS

На компьютере с исходниками соберите бинарник для той же архитектуры и скопируйте его вместе с примером настройки и unit:

```sh
cd /Users/germanbakunov/Desktop/Projects/fazwaz-tg-bot
mkdir -p bin
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/fazwaz-tg-bot .
scp bin/fazwaz-tg-bot bot.example.json deploy/systemd/fazwaz-tg-bot.service ADMIN@VPS:/tmp/
ssh ADMIN@VPS
```

На VPS с Debian или Ubuntu утилита `dwebp` входит в пакет `webp`. Пользователь и каталоги `fazwaz` берутся из существующей установки backend. Для новой очереди установите обновлённый unit с `StateDirectory=fazwaz-tg-bot`. Скрипт обновления бинарника сам unit не заменяет. Убедитесь, что backend уже применил миграцию 0003.

```sh
sudo apt-get update
sudo apt-get install -y webp
sudo install -d -o root -g fazwaz -m 750 /etc/fazwaz
sudo install -o root -g fazwaz -m 750 /tmp/fazwaz-tg-bot /srv/fazwaz/bin/fazwaz-tg-bot
sudo install -o root -g root -m 644 /tmp/fazwaz-tg-bot.service /etc/systemd/system/fazwaz-tg-bot.service
sudo test -e /etc/fazwaz/bot.json ||
  sudo install -o root -g fazwaz -m 640 /tmp/bot.example.json /etc/fazwaz/bot.json
sudoedit /etc/fazwaz/bot.json
```

Заполните два токена и `manager_ids`. Если каталог API хранит фотографии по другому пути, укажите его в `images_root`. Токены можно получить через BotFather. Для каждого токена используйте один запущенный экземпляр long polling. Если для токена раньше был задан webhook, удалите его перед запуском.

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now fazwaz-tg-bot
sudo systemctl status fazwaz-tg-bot --no-pager
sudo journalctl -u fazwaz-tg-bot -n 50 --no-pager
```

Для ручной проверки откройте внутренний бот из аккаунта менеджера и нажмите `/start`. Затем из клиентского бота выполните поиск, откройте объявление и отправьте заявку. Убедитесь, что уведомление с номером пришло менеджеру, а команды `/menu` и `/start` открывают главное меню в клиентском боте. При проблемах с фото проверьте доступ пользователя `fazwaz` к пути из `photos[].path` и наличие `dwebp`.

После редактирования настроек перезапустите бота:

```sh
sudo systemctl restart fazwaz-tg-bot
```

## Диагностика по журналу

Бот пишет JSON в stderr, который собирает systemd. По умолчанию уровень `INFO`.

```sh
sudo journalctl -u fazwaz-tg-bot -f -o cat
sudo journalctl -u fazwaz-tg-bot --since "30 minutes ago" -o cat
sudo journalctl -u fazwaz-tg-bot --since "30 minutes ago" -o cat --grep '"level":"WARN"'
```

Для поиска цепочки найдите `update.received`, затем отфильтруйте журнал по его `bot` и `update_id`. Например, если установлен `jq` и ID равен 123:

```sh
sudo journalctl -u fazwaz-tg-bot --since "30 minutes ago" -o cat |
  jq -R 'fromjson? | select(.bot == "client" and .update_id == 123)'
```

- `telegram.poll.failed` показывает сбой получения обновлений. Код 409 обычно указывает на другой polling или активный webhook.
- `backend.request.failed` содержит маршрут, метод, длительность и ошибку API.
- `telegram.request.failed` содержит метод Telegram, целевого бота и код с диагностической причиной, если она распознана.
- `telegram.request.ok` для `sendMessage` или `editMessageText` подтверждает успешный ответ Telegram API.
- `update.processed` показывает итоговый этап и время обработки. Само событие не гарантирует отправку сообщения.

Для подробной диагностики задайте `LOG_LEVEL=DEBUG` в окружении сервиса и перезапустите его. В этом режиме также записываются успешные GET-запросы к backend. Журнал не содержит токенов, текста сообщений и телефонов. `update_id` относится к конкретному боту.

## Проверка экрана ошибки

Для автоматической проверки запустите `go test ./...`. Тесты имитируют ошибки API без остановки backend и без обращения к Telegram.

Чтобы увидеть экран в Telegram, запустите тестовый экземпляр бота с отдельными токенами и переменной `BOT_ERROR_PREVIEW=1`:

```sh
BOT_ERROR_PREVIEW=1 go run . -config bot.test.json
```

Отправьте клиентскому боту `/test_error`. Команда показывает экран ошибки без запроса к backend. Без переменной команда отключена. Не запускайте два экземпляра с одинаковыми токенами одновременно. После проверки выключите тестовый экземпляр. Для проверки реального сбоя направьте `backend_url` тестового экземпляра на свободный локальный порт и отправьте `/start`. Детали сбоя останутся в журнале.

## Автоматические тесты

Запустите `./scripts/test-coverage.sh`, чтобы выполнить тесты и проверить порог покрытия 90%. При падении тестов или снижении покрытия скрипт завершится с ошибкой.

Для проверки гонок используйте `go test -race ./...`. Для подробного отчёта по функциям выполните `go test -coverprofile=coverage.out ./...`, затем `go tool cover -func=coverage.out`.

Сценарий `TestSimulatedBotSearchAndRequest` в `bot_simulation_test.go` передаёт боту сообщения и нажатия кнопок из ответов имитированного Telegram API. Он проверяет фильтры, страницы, карточку и заявку. HTTP-запросы к Telegram и backend перехватываются тестовым транспортом. Настоящие токены и работающий backend не нужны. Отдельные тесты проверяют polling, ошибки, повторную отправку заявки и обработку фотографий.


Короткий сквозной прогон рассчитан на 5 и 10 пользователей. Запустите `./audit/run.sh --pilot` из корня репозитория. Стенд собирает соседний backend, открывает loopback, создаёт временные SQLite и синтетическое фото, имитирует задержку одного чата, ответы Telegram 429 при отправке альбома и уведомления, а также потерю ответа после коммита заявки. Скрипт сверяет заявки и доставку по SQLite.

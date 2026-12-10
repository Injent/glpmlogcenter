const timestamp = new Intl.DateTimeFormat('ru-RU', {
  dateStyle: 'medium', timeStyle: 'medium',
})

export const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone

export function date(value) {
  return value ? timestamp.format(new Date(value)) : '—'
}

export function dateInput(value = new Date(), includeTime = false) {
  const part = (n) => String(n).padStart(2, '0')
  const day = [value.getFullYear(), part(value.getMonth() + 1), part(value.getDate())].join('-')
  return includeTime ? day + 'T' + part(value.getHours()) + ':' + part(value.getMinutes()) : day
}

export function localISO(value, nextDay = false) {
  if (!value) return undefined
  const local = new Date(value.includes('T') ? value : value + 'T00:00:00')
  if (nextDay) local.setDate(local.getDate() + 1)
  if (Number.isNaN(local.getTime())) throw new Error('Проверьте выбранные даты.')
  return local.toISOString()
}

export const range = (value) => value ? date(value.from) + ' — ' + date(value.to) : '—'

export const label = {
  LOCAL_ONLY: 'Локальный сбор', ACTIVE: 'Активна', STOPPED: 'Остановлена',
  waiting: 'Ожидает связи', uploading: 'Выгружается', complete: 'Готово',
  partial: 'Частично', no_data: 'Данных нет', cancelled: 'Отменён', expired: 'Истёк',
  pending: 'Ожидает обработки', mapping_missing: 'Маппинг отсутствует', failed: 'Ошибка Retrace',
  deobfuscated: 'Стек восстановлен', not_required: 'Retrace не требуется',
  available: 'Маппинг загружен', missing: 'Нет маппинга',
  foreground: 'Пользовательская', background: 'Фоновая', safe_mode: 'Safe Mode',
  log: 'Логи', event: 'События', exception: 'Исключения',
  'policy.ACTIVE': 'Включение диагностики', 'policy.STOPPED': 'Остановка диагностики',
  'policy.LOCAL_ONLY': 'Переход к локальному сбору', 'command.create': 'Запрос выгрузки',
  'tracking.stop': 'Остановка отслеживания пользователя',
}

export function deviceName(device) {
  return [device?.manufacturer, device?.model].filter(Boolean).join(' ') || 'Устройство GLPM'
}

export function androidName(device) {
  return device?.androidVersion ? 'Android ' + device.androidVersion : '—'
}

export const commandStates = ['waiting', 'uploading']

export const errorText = {
  unauthorized: 'Токен недействителен или доступ отозван.',
  collection_disabled: 'Включите диагностику перед запросом выгрузки.',
  invalid_policy: 'Проверьте срок действия и параметры политики.',
  invalid_command: 'Проверьте диапазон, срок и типы записей.',
  not_found: 'Запрошенный объект не найден.',
  internal_error: 'Сервис не смог выполнить запрос.',
  queue_full: 'У установки уже 50 открытых запросов.',
}

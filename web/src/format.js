const pad = value => String(value).padStart(2, '0')

export const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone

export function date(value) {
  if (!value) return '—'
  const parsed = new Date(value)
  if (Number.isNaN(parsed.getTime())) return '—'
  return `${parsed.getFullYear()}.${pad(parsed.getMonth() + 1)}.${pad(parsed.getDate())} ` +
    `${pad(parsed.getHours())}:${pad(parsed.getMinutes())}:${pad(parsed.getSeconds())}`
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
  'tracking.policy': 'Изменение параметров выгрузки',
  'tracking.stop': 'Остановка отслеживания пользователя',
}

export function deviceName(device) {
  return [device?.manufacturer, device?.model].filter(Boolean).join(' ') || 'Устройство GLPM'
}

export function androidName(device) {
  return device?.androidVersion ? 'Android ' + device.androidVersion : '—'
}

export const trackingStatus = {
  tracking: ['Активно', 'success'],
  stopped: ['Остановлено', 'secondary'],
  expired: ['Срок истёк', 'warn'],
}

export const periods = [
  { label: 'Последний час', value: 1 },
  { label: 'Последний день', value: 24 },
  { label: 'Последняя неделя', value: 168 },
]

export function recentRange(hours, now = new Date()) {
  return { from: new Date(now.getTime() - hours * 3600000).toISOString(), to: now.toISOString() }
}

export function inclusiveDays([first, last]) {
  const after = new Date(last.getFullYear(), last.getMonth(), last.getDate() + 1)
  return { from: first.toISOString(), to: after.toISOString() }
}

const memoryNumber = new Intl.NumberFormat('ru-RU', { maximumFractionDigits: 2 })
const deviceLabels = {
  manufacturer: 'Производитель', model: 'Модель', product: 'Устройство',
  cpuArchitecture: 'Архитектура CPU', cpuCores: 'Ядер CPU',
  appHeapLimitBytes: 'Лимит ОЗУ приложения',
  totalRamBytes: 'ОЗУ устройства', totalDataBytes: 'Внутреннее хранилище (занято / всего)',
  androidVersion: 'Версия Android',
  emulator: 'Эмулятор', rooted: 'Root', debuggerAttached: 'Отладчик',
  batteryLevel: 'Заряд батареи', chargingState: 'Состояние зарядки',
  proximityEnabled: 'Датчик приближения', deviceOrientation: 'Ориентация устройства',
  uiOrientation: 'Ориентация интерфейса', usedRamBytes: 'Занятая RAM',
  availableRamBytes: 'Доступно ОЗУ системе', usedDataBytes: 'Занято во внутреннем хранилище',
  availableDataBytes: 'Доступно во внутреннем хранилище', measuredAt: 'Время замера',
  foreground: 'На переднем плане', processes: 'Процессы',
}

export function deviceDetails(device) {
  const hasStorageTotal = Number.isFinite(device?.totalDataBytes)
  return Object.entries(device || {}).filter(([key]) => {
    if (['androidCodename', 'usedAppRamBytes', 'availableAppRamBytes'].includes(key)) return false
    return !hasStorageTotal || key !== 'usedDataBytes'
  }).map(([key, value]) => {
    let formatted = value ?? '—'
    if (typeof value === 'boolean') formatted = value ? 'Да' : 'Нет'
    if (typeof value === 'object' && value !== null) formatted = JSON.stringify(value)
    if (key.endsWith('Bytes') && typeof value === 'number') {
      formatted = memoryNumber.format(value / 1e9) + ' ГБ'
      if (key === 'appHeapLimitBytes') formatted += ' (' + memoryNumber.format(value / 1e6) + ' МБ)'
      if (key === 'totalDataBytes') {
        const used = device.usedDataBytes
        const amount = Number.isFinite(used) && used >= 0 && used <= value ? memoryNumber.format(used / 1e9) : '—'
        formatted = amount + ' / ' + formatted
      }
    }
    if (key === 'measuredAt' && value) formatted = date(value)
    return [deviceLabels[key] || key, formatted]
  })
}

<script setup>
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import {
  Activity, ArrowLeft, ArrowRight, Boxes, ChevronRight, ClipboardList, Database,
  FileText, History, Layers3, LogOut, RefreshCw, Search, ShieldCheck, Smartphone,
  Terminal, Users, X,
} from '@lucide/vue'
import { androidName, commandStates, date, dateInput, deviceName, errorText, label, localISO, range, timezone } from './format'

const tabs = [
  { id: 'overview', name: 'Обзор', icon: Smartphone },
  { id: 'commands', name: 'Выгрузки', icon: History },
  { id: 'logs', name: 'Логи', icon: Terminal },
  { id: 'events', name: 'События', icon: Activity },
  { id: 'audit', name: 'Журнал действий', icon: ClipboardList },
]

const token = ref('')
const draftToken = ref('')
const operator = ref('')
const authBusy = ref(false)
const view = ref('tracking')
const selectedId = ref('')
const installation = ref(null)
const tab = ref('overview')
const error = ref('')
const notice = ref('')
const search = ref('')
const searched = ref('')
const dialog = ref('')
const actionBusy = ref(false)
const focused = ref(null)
const commandDetail = ref(null)
const stackMode = ref('restored')
const activeBuild = ref(null)
const currentWatch = ref(null)
const watchUser = ref('')
const fromTracking = ref(false)
let watchGeneration = 0
const overlay = ref(null)
const types = Object.entries(label).filter(([key]) => ['log', 'event', 'exception'].includes(key))
const levels = ['VERBOSE', 'DEBUG', 'INFO', 'WARN', 'ERROR', 'ASSERT']
const logFilters = reactive({ q: '', tag: '', level: '', sessionId: '', from: '', to: '' })
const eventFilters = reactive({ eventName: '', operationId: '', sessionId: '' })
const sessionFilters = reactive({ kind: '' })
const buildFilters = reactive({ versionCode: '', buildId: '' })
const commandForm = reactive({ from: '', to: '', expiresAt: '', types: [] })
const policyForm = reactive({ mode: 'ACTIVE', expiresAt: '', level: 'INFO', bufferBytes: 0, retentionSeconds: 0 })
const selectedSession = ref(null)
let timer
let selectionGeneration = 0

async function api(path, { method = 'GET', body, signal, credential = token.value } = {}) {
  const headers = { Authorization: 'Bearer ' + credential }
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  const response = await fetch(import.meta.env.BASE_URL + 'v1/admin' + path, { method, headers, signal, body: body === undefined ? undefined : JSON.stringify(body) })
  if (!response.ok) {
    const data = await response.json().catch(() => ({}))
    throw new Error(errorText[data.code] || data.message || 'Ошибка запроса (' + response.status + ').')
  }
  return response.json()
}

function address(path, params = {}) {
  const query = new URLSearchParams(Object.entries(params).filter(([, value]) => value !== '' && value != null))
  return query.size ? path + '?' + query : path
}

function resource(url) {
  const state = reactive({ items: [], next: null, busy: false, ready: false })
  let controller
  let loadedPath = ''
  function reset() {
    controller?.abort()
    loadedPath = ''
    Object.assign(state, { items: [], next: null, busy: false, ready: false })
  }
  async function load({ more = false, quiet = false } = {}) {
    if (quiet && (state.busy || !state.ready)) return
    if (more && state.next === null) return
    const path = more ? loadedPath : url()
    if (!path) return
    controller?.abort()
    const request = new AbortController()
    controller = request
    if (!quiet) state.busy = true
    try {
      const result = await api(quiet ? path : addressWithOffset(path, more ? state.next : 0), { signal: request.signal })
      if (request.signal.aborted) return
      state.items = more ? [...state.items, ...result.items] : result.items
      state.next = result.nextOffset
      state.ready = true
      loadedPath = path
    } catch (reason) {
      if (!request.signal.aborted && !quiet) error.value = reason.message
    } finally {
      if (controller === request) state.busy = false
    }
  }
  return { state, load, reset }
}

function addressWithOffset(path, offset) {
  return path + (path.includes('?') ? '&' : '?') + 'offset=' + offset
}

function pathFor(name, params) {
  if (!selectedId.value) return ''
  return address('/installations/' + selectedId.value + '/' + name, params)
}

const results = resource(() => address('/installations', { userId: searched.value }))
const sessions = resource(() => pathFor('sessions', sessionFilters))
const commands = resource(() => pathFor('commands'))
const audit = resource(() => pathFor('audit'))
const logs = resource(() => pathFor('records', {
  ...logFilters, type: 'log,exception', from: localISO(logFilters.from), to: localISO(logFilters.to, true),
}))
const events = resource(() => pathFor('records', {
  ...eventFilters, type: 'event', order: eventFilters.operationId ? 'asc' : '',
}))
const builds = resource(() => address('/builds', buildFilters))
const tracked = resource(() => '/tracking')
const watchedDevices = resource(() => currentWatch.value ? '/tracking/' + currentWatch.value.trackingId + '/installations' : '')
const watchedLogs = resource(() => currentWatch.value ? '/tracking/' + currentWatch.value.trackingId + '/records' : '')
const watchResources = [watchedDevices, watchedLogs]
const allResources = [results, sessions, commands, audit, logs, events, builds, tracked, ...watchResources]
const localResources = [sessions, commands, audit, logs, events]
const currentResource = computed(() => ({ overview: sessions, commands, logs, events, audit })[tab.value])
const pendingCommand = computed(() => commands.state.items.some((command) => commandStates.includes(command.status)))
const overlayOpen = computed(() => Boolean(dialog.value || focused.value || commandDetail.value || activeBuild.value))
let previousFocus
watch(overlayOpen, (isOpen) => {
  if (isOpen) {
    previousFocus = document.activeElement
    overlay.value?.querySelector('button')?.focus()
  } else if (previousFocus?.isConnected) {
    previousFocus.focus()
  }
}, { flush: 'post' })

async function signIn() {
  error.value = ''
  authBusy.value = true
  try {
    const candidate = draftToken.value.trim()
    const result = await api('/me', { credential: candidate })
    token.value = candidate
    operator.value = result.operator
    draftToken.value = ''
    void tracked.load()
  } catch (reason) {
    error.value = reason.message
  } finally {
    authBusy.value = false
  }
}

function signOut() {
  token.value = ''
  operator.value = ''
  selectionGeneration++
  selectedId.value = ''
  installation.value = null
  searched.value = ''
  search.value = ''
  Object.assign(logFilters, { q: '', tag: '', level: '', sessionId: '', from: '', to: '' })
  Object.assign(eventFilters, { eventName: '', operationId: '', sessionId: '' })
  Object.assign(sessionFilters, { kind: '' })
  Object.assign(buildFilters, { versionCode: '', buildId: '' })
  selectedSession.value = null
  activeBuild.value = null
  focused.value = null
  commandDetail.value = null
  currentWatch.value = null
  fromTracking.value = false
  watchGeneration++
  dialog.value = ''
  notice.value = ''
  error.value = ''
  view.value = 'tracking'
  allResources.forEach((item) => item.reset())
}

function submitSearch() {
  error.value = ''
  searched.value = search.value.trim()
  results.reset()
  if (searched.value) void results.load()
}

async function refreshInstallation(quiet = false) {
  const id = selectedId.value
  const generation = selectionGeneration
  if (!id) return
  try {
    const result = await api('/installations/' + id)
    if (selectionGeneration === generation && selectedId.value === id) installation.value = result
  } catch (reason) {
    if (!quiet && selectionGeneration === generation) error.value = reason.message
  }
}

async function openInstallation(item, trackedOrigin = false) {
  fromTracking.value = trackedOrigin
  selectionGeneration++
  selectedId.value = item.installationId
  installation.value = item
  view.value = 'installations'
  focused.value = null
  commandDetail.value = null
  error.value = ''
  notice.value = ''
  selectedSession.value = null
  logFilters.sessionId = ''
  eventFilters.sessionId = ''
  localResources.forEach((item) => item.reset())
  await Promise.all([changeTab('overview'), refreshInstallation()])
}

function backToSearch() {
  selectionGeneration++
  selectedId.value = ''
  installation.value = null
  focused.value = null
  commandDetail.value = null
  notice.value = ''
  error.value = ''
  localResources.forEach((item) => item.reset())
  if (fromTracking.value && currentWatch.value) {
    fromTracking.value = false
    view.value = 'tracking'
    void refreshTracking()
  }
}

function changeView(next) {
  view.value = next
  focused.value = null
  commandDetail.value = null
  error.value = ''
  notice.value = ''
  if (next === 'builds' && !builds.state.ready) void builds.load()
  if (next === 'tracking') backToTracking()
}

function backToTracking() {
  watchGeneration++
  currentWatch.value = null
  watchResources.forEach((item) => item.reset())
  void tracked.load()
}

function openTracking(item) {
  watchGeneration++
  currentWatch.value = item
  error.value = ''
  notice.value = ''
  watchResources.forEach((item) => item.reset())
  void refreshTracking()
}

async function refreshTracking(quiet = false) {
  const item = currentWatch.value
  if (!item) return tracked.load({ quiet })
  const generation = watchGeneration
  try {
    const result = await api('/tracking/' + item.trackingId)
    if (generation !== watchGeneration || view.value !== 'tracking') return
    currentWatch.value = result
    await Promise.all(watchResources.map((resource) => {
      if (quiet && resource.state.items.length > 50) return
      return resource.load({ quiet })
    }))
  } catch (reason) {
    if (!quiet && generation === watchGeneration) error.value = reason.message
  }
}

function watchStatus(item) {
  if (item.status === 'tracking') return item.installationCount ? 'Отслеживается' : 'Ожидает устройство'
  return item.status === 'stopped' ? 'Остановлено' : 'Срок истёк'
}

function watchDeviceName(id) {
  const device = watchedDevices.state.items.find((item) => item.installationId === id)
  return device ? deviceName(device.device) : id
}

function apply(resource) {
  error.value = ''
  if (resource === logs && logFilters.from && logFilters.to && logFilters.from > logFilters.to) {
    error.value = 'Дата начала должна предшествовать дате окончания.'
    return
  }
  void resource.load()
}

async function changeTab(next) {
  tab.value = next
  focused.value = null
  commandDetail.value = null
  error.value = ''
  if (!currentResource.value.state.ready) await currentResource.value.load()
}

function useSession(session) {
  selectedSession.value = session
  logFilters.sessionId = session.sessionId
  void changeTab('logs')
  if (logs.state.ready) void logs.load()
}

function showOperation(record) {
  eventFilters.operationId = record.event.operationId
  eventFilters.sessionId = ''
  eventFilters.eventName = ''
  focused.value = null
  void events.load()
}

async function nearbyLogs(record) {
  const generation = selectionGeneration
  Object.assign(logFilters, { sessionId: record.session.sessionId, from: '', to: '', q: '', tag: '', level: '' })
  const reload = logs.state.ready
  await changeTab('logs')
  if (reload) void logs.load()
  if (generation !== selectionGeneration || tab.value !== 'logs') return
  const before = pathFor('records', { type: 'log,exception', sessionId: record.session.sessionId, beforeSequence: record.sequence, limit: 3 })
  const after = pathFor('records', { type: 'log,exception', sessionId: record.session.sessionId, afterSequence: record.sequence, limit: 3 })
  try {
    const [left, right] = await Promise.all([api(before), api(after)])
    if (generation === selectionGeneration && tab.value === 'logs') {
      focused.value = { kind: 'nearby', event: record, items: [...left.items.reverse(), ...right.items] }
    }
  } catch (reason) {
    if (generation === selectionGeneration) error.value = reason.message
  }
}

function openRecord(record) {
  stackMode.value = record.restoredStack ? 'restored' : 'original'
  focused.value = { kind: 'record', record }
}

async function refreshRecord(record) {
  try {
    const result = await api(address('/installations/' + record.installationId + '/records', { recordId: record.recordId, limit: 1 }))
    if (focused.value?.record === record && result.items.length) focused.value.record = result.items[0]
  } catch (reason) {
    error.value = reason.message
  }
}

async function openCommand(command) {
  const generation = selectionGeneration
  commandDetail.value = command
  try {
    const result = await api('/commands/' + command.commandId)
    if (generation === selectionGeneration && commandDetail.value?.commandId === result.commandId) commandDetail.value = result
  } catch (reason) {
    if (generation === selectionGeneration) error.value = reason.message
  }
}

function openDialog(kind) {
  if (kind === 'track') watchUser.value = currentWatch.value?.userId || ''
  const now = new Date()
  const next = new Date(now.getTime() + 24 * 3600 * 1000)
  if (kind === 'policy') {
    const p = installation.value.policy
    Object.assign(policyForm, { ...p, mode: 'ACTIVE', expiresAt: dateInput(p.mode === 'ACTIVE' ? new Date(p.expiresAt) : next, true) })
  }
  if (kind === 'command') {
    const p = installation.value.policy
    Object.assign(commandForm, {
      from: dateInput(now), to: dateInput(now), expiresAt: dateInput(new Date(Math.min(next.getTime(), Date.parse(p.expiresAt))), true),
      types: ['log', 'event', 'exception'],
    })
  }
  error.value = ''
  notice.value = ''
  dialog.value = kind
}

async function performAction() {
  if (actionBusy.value) return
  error.value = ''
  actionBusy.value = true
  const base = '/installations/' + selectedId.value
  const generation = selectionGeneration
  try {
    if (dialog.value === 'track') {
      const userId = watchUser.value.trim()
      if (!userId) throw new Error('Введите userId.')
      watchGeneration++
      const result = await api('/tracking', { method: 'POST', body: { userId } })
      if (generation !== selectionGeneration) return
      dialog.value = ''
      if (currentWatch.value?.trackingId === result.trackingId) {
        currentWatch.value = result
        await refreshTracking()
      } else {
        await tracked.load()
      }
      return
    }
    if (dialog.value === 'stop-tracking') {
      watchGeneration++
      const result = await api('/tracking/' + currentWatch.value.trackingId + '/stop', { method: 'POST' })
      if (generation !== selectionGeneration) return
      currentWatch.value = result
      notice.value = 'Отслеживание остановлено.'
      dialog.value = ''
      await refreshTracking()
      return
    }
    if (dialog.value === 'command') {
      const from = localISO(commandForm.from)
      const to = localISO(commandForm.to, true)
      if (from >= to || !commandForm.types.length) throw new Error('Проверьте даты и выберите хотя бы один тип записи.')
      await api(base + '/commands', { method: 'POST', body: { from, to, expiresAt: localISO(commandForm.expiresAt), types: commandForm.types } })
      if (generation !== selectionGeneration) return
      notice.value = 'Запрос добавлен в очередь.'
      dialog.value = ''
      await changeTab('commands')
      await commands.load()
    } else {
      const body = dialog.value === 'stop' ? { mode: 'STOPPED' } : {
        mode: policyForm.mode, expiresAt: policyForm.mode === 'ACTIVE' ? localISO(policyForm.expiresAt) : null,
        level: policyForm.level, bufferBytes: policyForm.bufferBytes, retentionSeconds: policyForm.retentionSeconds,
      }
      await api(base + '/policy', { method: 'PUT', body })
      if (generation !== selectionGeneration) return
      notice.value = body.mode === 'STOPPED' ? 'Сервер остановил приём новых пачек.' : 'Политика обновлена.'
      dialog.value = ''
      await refreshInstallation()
      if (commands.state.ready) await commands.load()
    }
  } catch (reason) {
    if (generation === selectionGeneration) error.value = reason.message
  } finally {
    actionBusy.value = false
  }
}

async function refreshView() {
  if (view.value === 'tracking') return refreshTracking()
  if (view.value === 'builds') return builds.load()
  if (!selectedId.value) return searched.value && results.load()
  const active = focused.value?.record
  await Promise.all([refreshInstallation(), currentResource.value.load()])
  if (active && focused.value?.record?.recordId === active.recordId) {
    const updated = currentResource.value.state.items.find((item) => item.recordId === active.recordId)
    if (updated) focused.value.record = updated
  }
}

onMounted(() => {
  timer = setInterval(() => {
    if (!token.value || document.hidden) return
    if (view.value === 'tracking') {
      if (currentWatch.value || tracked.state.items.length <= 50) void refreshTracking(true)
      return
    }
    if (!selectedId.value || view.value !== 'installations') return
    void refreshInstallation(true)
    if (tab.value === 'commands' && pendingCommand.value && commands.state.items.length <= 50) void commands.load({ quiet: true })
  }, 8000)
})
onUnmounted(() => { clearInterval(timer); allResources.forEach((item) => item.reset()) })

const buildVersion = (build) => build.versionName + ' · ' + build.versionCode
const json = (value) => JSON.stringify(value, null, 2)
const recordMessage = (record) => record.log?.message ?? record.exception?.message ?? ''
const operationFields = [
  ['operationStage', 'Этап операции'], ['outbreakCode', 'Код очага'], ['vidvoSelected', 'Выбранный вид ВО'],
  ['vidvoRequest', 'В запросе'], ['vidvoResponse', 'В ответе'], ['applied', 'Ответ применён'], ['decision', 'Решение клиента'],
]
</script>

<template>
  <div v-if="!token" class="login-layout">
    <div class="login-panel">
      <div class="brand login-brand"><span class="brand-icon"><Activity :size="24" /></span><span>GLPM<small>Диагностика</small></span></div>
      <form class="login-form" @submit.prevent="signIn">
        <h1>Вход в консоль</h1>
        <p>Введите токен оператора.</p>
        <label>Токен доступа<input v-model="draftToken" type="password" autocomplete="off" required autofocus></label>
        <div v-if="error" class="alert error" role="alert">{{ error }}</div>
        <button class="primary" :disabled="authBusy">{{ authBusy ? 'Проверяем доступ…' : 'Войти' }}</button>
      </form>
    </div>
  </div>

  <div v-else class="shell">
    <aside class="sidebar" :inert="overlayOpen">
      <div class="brand"><span class="brand-icon"><Activity :size="23" /></span><span>GLPM<small>Диагностика</small></span></div>
      <nav aria-label="Разделы">
        <button :class="{ current: view === 'tracking' }" @click="changeView('tracking')"><Users :size="19" /> Отслеживание</button>
        <button :class="{ current: view === 'installations' }" @click="changeView('installations')"><Smartphone :size="19" /> Установки</button>
        <button :class="{ current: view === 'builds' }" @click="changeView('builds')"><Boxes :size="19" /> Сборки</button>
      </nav>
      <div class="account">
        <div class="operator"><ShieldCheck :size="17" /><span>{{ operator }}</span></div>
        <button class="icon dark-icon" title="Выйти" aria-label="Выйти" @click="signOut"><LogOut :size="17" /></button>
      </div>
    </aside>

    <main :inert="overlayOpen">
      <header class="topbar">
        <div class="breadcrumb">
          <button v-if="view === 'installations' && installation" class="text-button" @click="backToSearch"><ArrowLeft :size="15" /> {{ fromTracking ? currentWatch?.userId : 'Установки' }}</button>
          <button v-else-if="view === 'tracking' && currentWatch" class="text-button" @click="backToTracking"><ArrowLeft :size="15" /> Отслеживание</button>
          <span v-else>{{ { tracking: 'Отслеживание', installations: 'Установки', builds: 'Сборки' }[view] }}</span>
          <template v-if="view === 'installations' && installation"><ChevronRight :size="15" /><span>{{ deviceName(installation.device) }}</span></template>
          <template v-if="view === 'tracking' && currentWatch"><ChevronRight :size="15" /><span>{{ currentWatch.userId }}</span></template>
        </div>
        <div class="top-actions"><span class="timezone">{{ timezone }}</span><button class="icon" title="Обновить" aria-label="Обновить" @click="refreshView"><RefreshCw :size="17" /></button></div>
      </header>

      <div class="content">
        <div v-if="error && !dialog" class="alert error" role="alert">{{ error }}<button class="icon" aria-label="Закрыть" @click="error = ''"><X :size="16" /></button></div>
        <div v-if="notice" class="alert success" role="status">{{ notice }}<button class="icon" aria-label="Закрыть" @click="notice = ''"><X :size="16" /></button></div>

        <template v-if="view === 'tracking'">
          <div v-if="!currentWatch" class="page-heading">
            <div><h1>Отслеживание</h1><p>Автоматическая выгрузка с устройств по userId.</p></div>
            <button class="primary" @click="openDialog('track')"><Users :size="17" /> Отследить</button>
          </div>
          <template v-if="!currentWatch">
            <div v-if="tracked.state.items.length" class="watch-grid">
              <button v-for="item in tracked.state.items" :key="item.trackingId" class="panel watch-card" @click="openTracking(item)">
                <span class="watch-head"><span class="watch-icon"><Users :size="19" /></span><ChevronRight :size="17" /></span>
                <span class="watch-id mono">{{ item.userId }}</span>
                <span class="status" :data-status="item.status">{{ watchStatus(item) }}</span>
                <span class="watch-counts"><span>Устройства <b>{{ item.installationCount }}</b></span><span>Записи <b>{{ item.recordCount }}</b></span></span>
                <small>{{ item.lastContact ? 'Последняя связь ' + date(item.lastContact) : 'Устройства ещё не подключались' }}</small>
              </button>
            </div>
            <div v-else class="panel empty landing"><span class="empty-icon"><Users :size="27" /></span><strong>{{ tracked.state.busy ? 'Загрузка…' : 'Список пуст' }}</strong><span>Нажмите «Отследить» и введите userId.</span></div>
            <button v-if="tracked.state.next !== null" class="secondary more" :disabled="tracked.state.busy" @click="tracked.load({ more: true })">Показать ещё</button>
          </template>
          <template v-else>
            <div class="page-heading installation-heading">
              <div><div class="heading-line"><h1 class="watch-title">{{ currentWatch.userId }}</h1><span class="status" :data-status="currentWatch.status">{{ watchStatus(currentWatch) }}</span></div><p>{{ currentWatch.status === 'tracking' ? 'Отслеживание до ' + date(currentWatch.expiresAt) : 'Последняя связь ' + date(currentWatch.lastContact) }}</p></div>
              <button v-if="currentWatch.status === 'tracking'" class="danger" @click="openDialog('stop-tracking')">Остановить отслеживание</button>
              <button v-else class="primary" @click="openDialog('track')">Отследить снова</button>
            </div>
            <section class="panel watch-section">
              <div class="section-heading"><h2><Smartphone :size="19" /> Устройства <small>{{ currentWatch.installationCount }}</small></h2></div>
              <div v-if="watchedDevices.state.items.length" class="table-wrap">
                <table>
                  <thead><tr><th>Устройство</th><th>ОС</th><th>Версия</th><th>Режим</th><th>Последняя связь</th></tr></thead>
                  <tbody>
                    <tr v-for="item in watchedDevices.state.items" :key="item.installationId">
                      <td><button class="value-link" @click="openInstallation(item, true)">{{ deviceName(item.device) }}</button><small class="mono">{{ item.installationId }}</small></td>
                      <td>{{ androidName(item.device) }}</td><td>{{ buildVersion(item.build) }}</td>
                      <td><span class="status" :data-status="item.policy.mode">{{ label[item.policy.mode] }}</span></td><td>{{ date(item.lastContact) }}</td>
                    </tr>
                  </tbody>
                </table>
              </div>
              <p v-else class="empty">{{ watchedDevices.state.busy ? 'Загрузка…' : 'Устройства появятся после связи с GLPM.' }}</p>
              <button v-if="watchedDevices.state.next !== null" class="secondary more" :disabled="watchedDevices.state.busy" @click="watchedDevices.load({ more: true })">Показать ещё</button>
            </section>
            <section class="panel">
              <div class="section-heading"><h2><Terminal :size="19" /> Логи и исключения</h2></div>
              <div v-if="watchedLogs.state.items.length" class="table-wrap logs">
                <table>
                  <thead><tr><th>Время устройства</th><th>Устройство</th><th>Уровень</th><th>Тег / тип</th><th>Сообщение</th></tr></thead>
                  <tbody>
                    <tr v-for="item in watchedLogs.state.items" :key="item.installationId + ':' + item.recordId">
                      <td>{{ date(item.deviceAt) }}</td><td>{{ watchDeviceName(item.installationId) }}</td>
                      <td><span class="log-level" :data-level="item.log?.level ?? 'ERROR'">{{ item.log?.level ?? 'ERROR' }}</span></td>
                      <td>{{ item.log?.tag ?? item.exception?.type }}</td>
                      <td class="message-cell"><button class="value-link message" @click="openRecord(item)">{{ recordMessage(item) || 'Открыть запись' }}</button><small v-if="item.exception">{{ label[item.retraceStatus] }}</small></td>
                    </tr>
                  </tbody>
                </table>
              </div>
              <p v-else class="empty">{{ watchedLogs.state.busy ? 'Загрузка…' : 'Логи появятся после первой выгрузки.' }}</p>
              <button v-if="watchedLogs.state.next !== null" class="secondary more" :disabled="watchedLogs.state.busy" @click="watchedLogs.load({ more: true })">Показать ещё</button>
            </section>
          </template>
        </template>

        <template v-else-if="view === 'builds'">
          <div class="page-heading"><div><h1>Сборки</h1><p>Маппинги R8 и состояние деобфускации.</p></div></div>
          <section class="panel">
            <form class="filters" @submit.prevent="apply(builds)">
              <label>Код версии<input v-model="buildFilters.versionCode" type="number" min="1" placeholder="Например, 142"></label>
              <label>Build ID<input v-model.trim="buildFilters.buildId" placeholder="Точный идентификатор"></label>
              <button class="primary"><Search :size="16" /> Найти</button>
            </form>
            <div class="table-wrap">
              <table>
                <thead><tr><th>Версия</th><th>Приложение / Build ID</th><th>Маппинг</th><th>В ожидании</th><th>Ошибки</th></tr></thead>
                <tbody>
                  <tr v-for="item in builds.state.items" :key="item.applicationId + item.buildId">
                    <td><button class="value-link" @click="activeBuild = item">{{ buildVersion(item) }}</button><small>{{ item.variant }}</small></td>
                    <td>{{ item.applicationId }}<small class="mono">{{ item.buildId }}</small></td>
                    <td><span class="status" :data-status="item.mappingStatus">{{ label[item.mappingStatus] }}</span></td>
                    <td>{{ item.waitingStacks }}</td><td>{{ item.failedStacks }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
            <p v-if="!builds.state.items.length" class="empty">{{ builds.state.busy ? 'Загрузка…' : 'Сборки не найдены.' }}</p>
            <button v-if="builds.state.next !== null" class="secondary more" :disabled="builds.state.busy" @click="builds.load({ more: true })">Показать ещё</button>
          </section>
        </template>

        <template v-else-if="!installation">
          <div class="page-heading"><div><h1>Установки</h1><p>Найдите приложение GLPM по идентификатору пользователя.</p></div></div>
          <section class="panel search-panel">
            <form class="filters" @submit.prevent="submitSearch">
              <label class="grow">User ID<input v-model="search" placeholder="Введите userId" required maxlength="256"></label>
              <button class="primary" :disabled="results.state.busy"><Search :size="17" /> Найти установки</button>
            </form>
            <div v-if="!searched" class="empty landing"><span class="empty-icon"><Smartphone :size="27" /></span><strong>Поиск установок</strong><span>Введите userId, чтобы открыть диагностику устройства.</span></div>
            <template v-else>
              <div v-if="results.state.items.length" class="table-wrap">
                <table>
                  <thead><tr><th>Устройство</th><th>ОС</th><th>Версия</th><th>Режим</th><th>Последняя связь</th><th></th></tr></thead>
                  <tbody>
                    <tr v-for="item in results.state.items" :key="item.installationId">
                      <td><button class="value-link" @click="openInstallation(item)">{{ deviceName(item.device) }}</button><small class="mono">{{ item.installationId }}</small></td>
                      <td>{{ androidName(item.device) }}</td><td>{{ buildVersion(item.build) }}</td>
                      <td><span class="status" :data-status="item.policy.mode">{{ label[item.policy.mode] }}</span></td>
                      <td>{{ date(item.lastContact) }}</td>
                      <td><button class="icon" aria-label="Открыть установку" @click="openInstallation(item)"><ChevronRight :size="18" /></button></td>
                    </tr>
                  </tbody>
                </table>
              </div>
              <p v-else class="empty">{{ results.state.busy ? 'Ищем установки…' : 'У этого пользователя нет установок.' }}</p>
              <button v-if="results.state.next !== null" class="secondary more" :disabled="results.state.busy" @click="results.load({ more: true })">Показать ещё</button>
            </template>
          </section>
        </template>

        <template v-else>
          <div class="page-heading installation-heading">
            <div>
              <div class="heading-line"><h1>{{ deviceName(installation.device) }}</h1><span class="status" :data-status="installation.policy.mode">{{ label[installation.policy.mode] }}</span></div>
              <p>{{ androidName(installation.device) }} · {{ buildVersion(installation.build) }} · {{ installation.userId }}</p>
            </div>
            <div class="actions">
              <button v-if="installation.policy.mode !== 'STOPPED'" class="danger" @click="openDialog('stop')">Остановить</button>
              <button class="secondary" @click="openDialog('policy')">{{ installation.policy.mode === 'ACTIVE' ? 'Настроить' : 'Включить диагностику' }}</button>
              <button class="primary" :disabled="installation.policy.mode !== 'ACTIVE'" @click="openDialog('command')"><Database :size="16" /> Запросить выгрузку</button>
            </div>
          </div>

          <nav class="tabs" aria-label="Установка">
            <button v-for="item in tabs" :key="item.id" :class="{ selected: tab === item.id }" :aria-current="tab === item.id ? 'page' : undefined" @click="changeTab(item.id)">
              <component :is="item.icon" :size="17" /> {{ item.name }}
            </button>
          </nav>

          <template v-if="tab === 'overview'">
            <div class="stat-grid">
              <div class="panel stat"><span>Последняя связь</span><strong>{{ date(installation.lastContact) }}</strong><small class="mono">{{ installation.installationId }}</small></div>
              <div class="panel stat"><span>Установленная политика</span><strong>Ревизия {{ installation.policy.revision }} · {{ installation.policy.level }}</strong><small>{{ installation.policy.expiresAt ? 'До ' + date(installation.policy.expiresAt) : 'Без срока действия' }}</small></div>
              <div class="panel stat"><span>Применено на устройстве</span><strong>{{ installation.appliedPolicy ? label[installation.appliedPolicy.mode] + ' · ' + installation.appliedRevision : 'Нет подтверждения' }}</strong><small>{{ installation.appliedPolicy?.expiresAt ? 'До ' + date(installation.appliedPolicy.expiresAt) + ' · ' : '' }}{{ date(installation.appliedAt) }}</small></div>
              <div class="panel stat"><span>Интервал буфера</span><strong>{{ installation.buffer ? range(installation.buffer) : installation.bufferReportedAt ? 'Буфер пуст' : 'Нет отчёта' }}</strong><small>{{ installation.bufferReportedAt ? 'Отчёт ' + date(installation.bufferReportedAt) : 'Устройство ещё не отчиталось' }}</small></div>
            </div>
            <details class="panel metadata"><summary>Устройство и сборка</summary><pre>{{ json({ ...installation.device, ...installation.build }) }}</pre></details>
            <section class="panel">
              <div class="section-heading"><h2><Layers3 :size="19" /> Сессии</h2></div>
              <form class="filters" @submit.prevent="apply(sessions)">
                <label>Тип сессии<select v-model="sessionFilters.kind"><option value="">Все</option><option v-for="kind in ['foreground', 'background', 'safe_mode']" :key="kind" :value="kind">{{ label[kind] }}</option></select></label>
                <button class="secondary">Применить</button>
              </form>
              <div class="table-wrap">
                <table>
                  <thead><tr><th>Сессия</th><th>Тип</th><th>Начало</th><th>Последняя запись</th><th>Записей</th></tr></thead>
                  <tbody>
                    <tr v-for="item in sessions.state.items" :key="item.sessionId">
                      <td><button class="value-link mono" @click="useSession(item)">{{ item.sessionId }}</button><small>{{ buildVersion(item.build) }}</small></td>
                      <td>{{ label[item.kind] }}</td><td>{{ date(item.startedAt) }}</td><td>{{ date(item.lastAt) }}</td><td>{{ item.recordCount }}</td>
                    </tr>
                  </tbody>
                </table>
              </div>
              <p v-if="!sessions.state.items.length" class="empty">{{ sessions.state.busy ? 'Загрузка…' : 'Сессии появятся после выгрузки.' }}</p>
            </section>
          </template>

          <section v-else-if="tab === 'commands'" class="panel">
            <div class="section-heading"><h2><History :size="19" /> История выгрузок</h2></div>
            <div class="table-wrap">
              <table>
                <thead><tr><th>Запрошенный период</th><th>Статус</th><th>Принято</th><th>Фактический период</th><th>Создано</th></tr></thead>
                <tbody>
                  <tr v-for="item in commands.state.items" :key="item.commandId">
                    <td><button class="value-link" @click="openCommand(item)">{{ range(item.range) }}</button><small>{{ item.types.map((type) => label[type]).join(', ') }}{{ item.source === 'tracking' ? ' · Автоматически' : '' }}</small></td>
                    <td><span class="status" :data-status="item.status">{{ label[item.status] }}</span></td>
                    <td>{{ item.acceptedCount }}</td><td>{{ range(item.result?.range) }}</td><td>{{ date(item.createdAt) }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
            <p v-if="!commands.state.items.length" class="empty">{{ commands.state.busy ? 'Загрузка…' : 'Запросов выгрузки пока нет.' }}</p>
          </section>

          <section v-else-if="tab === 'logs'" class="panel">
            <div class="section-heading"><h2><Terminal :size="19" /> Логи и исключения</h2></div>
            <form class="filters" @submit.prevent="apply(logs)">
              <label class="grow">Сообщение<input v-model="logFilters.q" placeholder="Поиск по тексту"></label>
              <label>Тег<input v-model.trim="logFilters.tag" placeholder="Точный тег"></label>
              <label>Уровень<select v-model="logFilters.level"><option value="">Все</option><option v-for="level in levels" :key="level">{{ level }}</option></select></label>
              <label>Сессия<input v-model.trim="logFilters.sessionId" placeholder="Session ID"></label>
              <label>С<input v-model="logFilters.from" type="date"></label>
              <label>По<input v-model="logFilters.to" type="date"></label>
              <button class="secondary">Применить</button>
            </form>
            <details v-if="selectedSession && selectedSession.sessionId === logFilters.sessionId" class="metadata session-metadata"><summary>Данные процесса сессии</summary><pre>{{ json(selectedSession.device ?? null) }}</pre></details>
            <div class="table-wrap logs">
              <table>
                <thead><tr><th>№</th><th>Время устройства</th><th>Уровень</th><th>Тег / тип</th><th>Сообщение</th></tr></thead>
                <tbody>
                  <tr v-for="item in logs.state.items" :key="item.recordId">
                    <td>{{ item.sequence }}</td><td>{{ date(item.deviceAt) }}</td>
                    <td><span class="log-level" :data-level="item.log?.level ?? 'ERROR'">{{ item.log?.level ?? 'ERROR' }}</span></td>
                    <td>{{ item.log?.tag ?? item.exception?.type }}</td>
                    <td class="message-cell"><button class="value-link message" @click="openRecord(item)">{{ recordMessage(item) || 'Открыть запись' }}</button><small v-if="item.exception">{{ label[item.retraceStatus] }}</small></td>
                  </tr>
                </tbody>
              </table>
            </div>
            <p v-if="!logs.state.items.length" class="empty">{{ logs.state.busy ? 'Загрузка…' : 'Записей по этим фильтрам нет.' }}</p>
          </section>

          <section v-else-if="tab === 'events'" class="panel">
            <div class="section-heading"><h2><Activity :size="19" /> События</h2></div>
            <form class="filters" @submit.prevent="apply(events)">
              <label class="grow">Имя события<input v-model.trim="eventFilters.eventName" placeholder="Например, vnn_vidvo_sync_result"></label>
              <label>Сессия<input v-model.trim="eventFilters.sessionId" placeholder="Session ID"></label>
              <label>Операция<input v-model.trim="eventFilters.operationId" placeholder="Operation ID"></label>
              <button class="secondary">Применить</button>
            </form>
            <div class="table-wrap">
              <table>
                <thead><tr><th>№</th><th>Событие</th><th>Время устройства</th><th>Операция</th><th>Сессия</th></tr></thead>
                <tbody>
                  <tr v-for="item in events.state.items" :key="item.recordId">
                    <td class="mono">{{ item.sequence }}</td><td><button class="value-link mono" @click="openRecord(item)">{{ item.event.name }}</button></td>
                    <td>{{ date(item.deviceAt) }}</td><td class="mono">{{ item.event.operationId || '—' }}</td><td class="mono">{{ item.session.sessionId }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
            <p v-if="!events.state.items.length" class="empty">{{ events.state.busy ? 'Загрузка…' : 'Событий по этим фильтрам нет.' }}</p>
          </section>

          <section v-else class="panel">
            <div class="section-heading"><h2><ClipboardList :size="19" /> Журнал действий</h2></div>
            <div class="table-wrap">
              <table>
                <thead><tr><th>Действие</th><th>Оператор</th><th>Время</th><th>Детали</th></tr></thead>
                <tbody>
                  <tr v-for="item in audit.state.items" :key="item.id">
                    <td>{{ label[item.action] || item.action }}</td><td>{{ item.actor }}</td><td>{{ date(item.occurredAt) }}</td>
                    <td><button class="value-link" @click="focused = { kind: 'audit', entry: item }">Подробнее</button></td>
                  </tr>
                </tbody>
              </table>
            </div>
            <p v-if="!audit.state.items.length" class="empty">{{ audit.state.busy ? 'Загрузка…' : 'Действий пока нет.' }}</p>
          </section>
          <button v-if="currentResource.state.next !== null" class="secondary more" :disabled="currentResource.state.busy" @click="currentResource.load({ more: true })">Показать ещё</button>
        </template>
      </div>
    </main>

    <div v-if="dialog" ref="overlay" class="overlay" @click.self="!actionBusy && (dialog = '')" @keydown.esc="!actionBusy && (dialog = '')">
      <section class="modal" role="dialog" aria-modal="true" aria-labelledby="modal-heading">
        <div class="modal-heading">
          <h2 id="modal-heading">{{ { track: 'Отследить пользователя', 'stop-tracking': 'Остановить отслеживание?', policy: 'Политика диагностики', command: 'Запросить выгрузку', stop: 'Остановить диагностику?' }[dialog] }}</h2>
          <button class="icon" aria-label="Закрыть" :disabled="actionBusy" @click="dialog = ''"><X :size="20" /></button>
        </div>
        <form class="modal-body" @submit.prevent="performAction">
          <template v-if="dialog === 'track'">
            <label>User ID<input v-model="watchUser" placeholder="Введите userId" required maxlength="256"></label>
            <p>Устройства появятся после обращения GLPM. Отслеживание действует 24 часа, первая выгрузка запрашивает предыдущие сутки.</p>
          </template>
          <p v-else-if="dialog === 'stop-tracking'">Новые автоматические выгрузки прекратятся. Устройства и полученные записи останутся в карточке.</p>
          <template v-else-if="dialog === 'policy'">
            <label>Режим<select v-model="policyForm.mode"><option value="ACTIVE">Активная диагностика</option><option value="LOCAL_ONLY">Локальный сбор</option></select></label>
            <label v-if="policyForm.mode === 'ACTIVE'">Действует до · {{ timezone }}<input v-model="policyForm.expiresAt" type="datetime-local" required></label>
            <label>Уровень детализации<select v-model="policyForm.level"><option v-for="level in levels" :key="level">{{ level }}</option></select></label>
            <div class="form-grid">
              <label>Буфер, байт<input v-model.number="policyForm.bufferBytes" type="number" required min="1" max="1073741824"></label>
              <label>Хранение, секунд<input v-model.number="policyForm.retentionSeconds" type="number" required min="1" max="7776000"></label>
            </div>
          </template>
          <template v-else-if="dialog === 'command'">
            <p>Диапазон включает обе даты. Часовой пояс {{ timezone }}.</p>
            <div class="form-grid"><label>С даты<input v-model="commandForm.from" type="date" required></label><label>По дату<input v-model="commandForm.to" type="date" required></label></div>
            <label>Выгрузить до<input v-model="commandForm.expiresAt" type="datetime-local" required></label>
            <fieldset><legend>Типы записей</legend><label v-for="[type, name] in types" :key="type" class="check"><input v-model="commandForm.types" type="checkbox" :value="type"> {{ name }}</label></fieldset>
          </template>
          <p v-else>Сервер закроет приём новых пачек и отменит активные запросы. Приложение остановит запись после применения команды или истечения политики.</p>
          <div v-if="error" class="alert error" role="alert">{{ error }}</div>
          <div class="modal-actions"><button type="button" class="secondary" :disabled="actionBusy" @click="dialog = ''">Отмена</button><button :class="dialog.startsWith('stop') ? 'danger solid' : 'primary'" :disabled="actionBusy">{{ { stop: 'Остановить', 'stop-tracking': 'Остановить', track: 'Отследить', command: 'Запросить', policy: 'Сохранить' }[dialog] }}</button></div>
        </form>
      </section>
    </div>

    <div v-if="focused || commandDetail || activeBuild" ref="overlay" class="overlay drawer-overlay" @click.self="focused = commandDetail = activeBuild = null" @keydown.esc="focused = commandDetail = activeBuild = null">
      <section class="drawer" role="dialog" aria-modal="true" aria-labelledby="details-heading">
        <div class="modal-heading">
          <h2 id="details-heading">{{ activeBuild ? 'Сборка' : commandDetail ? 'Запрос выгрузки' : focused.kind === 'nearby' ? 'Соседние логи' : focused.kind === 'audit' ? label[focused.entry.action] : focused.record.event?.name || focused.record.exception?.type || 'Запись журнала' }}</h2>
          <button class="icon" aria-label="Закрыть" @click="focused = commandDetail = activeBuild = null"><X :size="20" /></button>
        </div>
        <div class="drawer-body">
          <div v-if="error" class="alert error" role="alert">{{ error }}</div>
          <template v-if="activeBuild">
            <span class="status" :data-status="activeBuild.mappingStatus">{{ label[activeBuild.mappingStatus] }}</span>
            <dl><dt>Приложение</dt><dd>{{ activeBuild.applicationId }}</dd><dt>Build ID</dt><dd class="mono">{{ activeBuild.buildId }}</dd><dt>Версия</dt><dd>{{ buildVersion(activeBuild) }}</dd><dt>Вариант</dt><dd>{{ activeBuild.variant }}</dd><dt>SHA-256</dt><dd class="mono">{{ activeBuild.mappingSha256 || '—' }}</dd><dt>Загружен</dt><dd>{{ date(activeBuild.mappingAt) }}</dd></dl>
          </template>
          <template v-else-if="commandDetail">
            <span class="status" :data-status="commandDetail.status">{{ label[commandDetail.status] }}</span>
            <dl><dt>Command ID</dt><dd class="mono">{{ commandDetail.commandId }}</dd><dt>Запрошено</dt><dd>{{ range(commandDetail.range) }}</dd><dt>Доступный период</dt><dd>{{ range(commandDetail.availableRange) }}</dd><dt>Фактический период</dt><dd>{{ range(commandDetail.result?.range) }}</dd><dt>Принято записей</dt><dd>{{ commandDetail.acceptedCount }}</dd><dt>Действует до</dt><dd>{{ date(commandDetail.expiresAt) }}</dd><dt v-if="commandDetail.result?.reason">Причина</dt><dd v-if="commandDetail.result?.reason">{{ commandDetail.result.reason }}</dd></dl>
            <button class="secondary" @click="openCommand(commandDetail)"><RefreshCw :size="15" /> Обновить статус</button>
          </template>
          <template v-else-if="focused.kind === 'audit'">
            <p>{{ focused.entry.actor }} · {{ date(focused.entry.occurredAt) }}</p>
            <pre>{{ json(focused.entry.details) }}</pre>
          </template>
          <template v-else-if="focused.kind === 'nearby'">
            <p class="mono">{{ focused.event.event.name }} · №{{ focused.event.sequence }}</p>
            <div v-for="item in focused.items" :key="item.recordId" class="nearby-row"><small>№{{ item.sequence }} · {{ date(item.deviceAt) }}</small><button class="value-link mono" @click="openRecord(item)">{{ recordMessage(item) || 'Открыть запись' }}</button></div>
            <p v-if="!focused.items.length">В этой сессии рядом с событием нет логов.</p>
          </template>
          <template v-else>
            <dl><dt>Сессия</dt><dd class="mono">{{ focused.record.session.sessionId }}</dd><dt>Порядковый номер</dt><dd>{{ focused.record.sequence }}</dd><dt>Время устройства</dt><dd>{{ date(focused.record.deviceAt) }}</dd><dt>Получено сервером</dt><dd>{{ date(focused.record.receivedAt) }}</dd><dt>Build ID</dt><dd class="mono">{{ focused.record.build.buildId }}</dd></dl>
            <template v-if="focused.record.event">
              <div class="actions">
                <button class="secondary" @click="nearbyLogs(focused.record)"><FileText :size="16" /> Соседние логи</button>
                <button v-if="focused.record.event.operationId" class="secondary" @click="showOperation(focused.record)">Все события операции <ArrowRight :size="16" /></button>
              </div>
              <p>Версия схемы {{ focused.record.event.schemaVersion }}</p>
              <dl v-if="focused.record.event.name.startsWith('vnn_vidvo_')">
                <template v-for="[field, name] in operationFields" :key="field">
                  <template v-if="Object.hasOwn(focused.record.event.fields, field)"><dt>{{ name }}</dt><dd>{{ json(focused.record.event.fields[field]) }}</dd></template>
                </template>
              </dl>
              <pre>{{ json(focused.record.event.fields) }}</pre>
            </template>
            <template v-else-if="focused.record.exception">
              <span class="status" :data-status="focused.record.retraceStatus">{{ label[focused.record.retraceStatus] }}</span>
              <p v-if="focused.record.retraceError">{{ focused.record.retraceError }}</p>
              <p>{{ focused.record.exception.message }} · {{ focused.record.exception.thread }}</p>
              <div class="segmented">
                <button :class="{ selected: stackMode === 'original' }" @click="stackMode = 'original'">Исходный стек</button>
                <button :class="{ selected: stackMode === 'restored' }" :disabled="!focused.record.restoredStack" @click="stackMode = 'restored'">Восстановленный</button>
                <button v-if="['pending', 'mapping_missing'].includes(focused.record.retraceStatus)" @click="refreshRecord(focused.record)"><RefreshCw :size="14" /> Обновить</button>
              </div>
              <pre>{{ stackMode === 'original' ? focused.record.exception.stack : focused.record.restoredStack }}</pre>
              <details class="metadata"><summary>Состояние устройства и причины</summary><pre>{{ json({ device: focused.record.exception.device, causes: focused.record.exception.causes, suppressed: focused.record.exception.suppressed }) }}</pre></details>
            </template>
            <pre v-else>{{ focused.record.log.message }}</pre>
          </template>
        </div>
      </section>
    </div>
  </div>
</template>

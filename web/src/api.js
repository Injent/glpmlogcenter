import { useRoute } from 'vue-router'
import { onScopeDispose, ref, shallowRef, watch } from 'vue'

const adminUrl = new URL('v1/admin', document.baseURI).href

const errors = {
  unauthorized: 'Токен недействителен или доступ отозван.',
  collection_disabled: 'Включите диагностику перед запросом выгрузки.',
  invalid_policy: 'Проверьте срок действия и параметры диагностики.',
  invalid_command: 'Проверьте диапазон, срок и типы записей.',
  not_found: 'Запрошенный объект не найден.',
  internal_error: 'Сервис не смог выполнить запрос.',
  queue_full: 'У установки уже 50 открытых запросов.',
  invalid_filter: 'Проверьте значения фильтров.',
  project_name_mismatch: 'Название проекта не совпадает.',
  project_name_exists: 'Проект с таким названием уже есть.',
}

export const operator = ref('')
let sessionRevision = 0

export async function restoreSession() {
  const account = await api('/me')
  operator.value = account.operator
}

export async function signIn(credential) {
  const account = await api('/session', { method: 'POST', credential })
  sessionRevision++
  operator.value = account.operator
}

export async function signOut() {
  try {
    await api('/session', { method: 'DELETE' })
  } catch (reason) {
    if (reason.status !== 401) throw reason
  }
  sessionRevision++
  operator.value = ''
}

export function endpoint(path, query = {}) {
  const params = new URLSearchParams(Object.entries(query).filter(([, value]) => value != null && value !== ''))
  return params.size ? path + '?' + params : path
}

export async function api(path, { query, method = 'GET', body, signal, credential } = {}) {
  const revision = sessionRevision
  const headers = {}
  if (credential) headers.Authorization = 'Bearer ' + credential
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  const response = await fetch(adminUrl + endpoint(path, query), {
    method, headers, signal, body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (!response.ok) {
    const data = await response.json().catch(() => ({}))
    if (response.status === 401 && !credential && revision === sessionRevision) operator.value = ''
    const error = new Error(errors[data.code] || data.message || 'Ошибка запроса (' + response.status + ').')
    error.status = response.status
    throw error
  }
  if (response.status === 204) return
  return response.json()
}

export async function allPages(path, { query, signal } = {}) {
  const items = []
  let offset = 0
  do {
    const page = await api(path, { query: { ...query, limit: 100, offset }, signal })
    items.push(...page.items)
    offset = page.nextOffset
  } while (offset != null)
  return items
}

export function useLoader(key, fetchValue, initial = null) {
  const data = shallowRef(initial)
  const busy = ref(false)
  const error = ref('')
  let controller
  let refreshPending = false

  async function load({ reset = false, quiet = false } = {}) {
    if (quiet && busy.value) {
      refreshPending = true
      return
    }
    refreshPending = false
    controller?.abort()
    controller = undefined
    if (reset) data.value = initial
    const value = key()
    busy.value = false
    if (!quiet) error.value = ''
    if (!value) return

    const request = new AbortController()
    controller = request
    busy.value = true
    try {
      const result = await fetchValue(value, request.signal)
      if (!request.signal.aborted) {
        data.value = result
        error.value = ''
      }
    } catch (reason) {
      if (!request.signal.aborted && !quiet) error.value = reason.message
    } finally {
      if (controller === request) {
        busy.value = false
        if (refreshPending) void load({ quiet: true })
      }
    }
  }

  watch(key, () => load({ reset: true }), { immediate: true })
  onScopeDispose(() => {
    controller?.abort()
    controller = undefined
  })
  return { data, busy, error, load }
}

export function useProjectPath() {
  return '/projects/' + encodeURIComponent(useRoute().params.projectId)
}

export function useUpdates(query, listeners) {
  const projectPath = useProjectPath()
  watch(() => {
    const stream = query()
    return stream && adminUrl + endpoint(projectPath + '/log-stream', stream)
  }, (url, _, onCleanup) => {
    if (!url) return
    let source
    let reconnect
    let watchdog
    const refresh = () => {
      for (const listener of Object.values(listeners)) listener()
    }

    function retry() {
      source.close()
      clearTimeout(watchdog)
      clearTimeout(reconnect)
      refresh()
      reconnect = setTimeout(connect, 3000)
    }

    function received() {
      clearTimeout(watchdog)
      // The server sends a heartbeat every 15 seconds, including on idle streams.
      watchdog = setTimeout(retry, 35000)
    }

    function connect() {
      source = new EventSource(url)
      // Even if a proxy buffers the initial event, refresh and try again.
      watchdog = setTimeout(retry, 8000)
      source.addEventListener('heartbeat', received)
      for (const [event, listener] of Object.entries(listeners)) {
        source.addEventListener(event, () => {
          received()
          listener()
        })
      }
      source.onerror = retry
    }

    function resume() {
      if (!document.hidden) refresh()
    }
    connect()
    document.addEventListener('visibilitychange', resume)
    onCleanup(() => {
      document.removeEventListener('visibilitychange', resume)
      clearTimeout(watchdog)
      clearTimeout(reconnect)
      source.close()
    })
  }, { immediate: true })
}

export function useDeadlineRefresh(deadline, refresh) {
  watch(deadline, (time, _, onCleanup) => {
    if (!Number.isFinite(time)) return
    const timer = setTimeout(refresh, Math.min(2147483647, Math.max(0, time - Date.now() + 100)))
    onCleanup(() => clearTimeout(timer))
  }, { immediate: true })
}

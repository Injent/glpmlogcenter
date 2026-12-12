<script setup>
import { computed, nextTick, ref, watch } from 'vue'
import DateRangeField from './DateRangeField.vue'
import { api, useLoader } from './api'
import { date, deviceDetails, inclusiveDays, label, periods, recentRange, timezone } from './format'

const props = defineProps({
  mode: { type: String, required: true },
  path: { type: String, required: true },
  sessions: { type: Array, required: true },
  hours: { type: Number, required: true },
  bounds: { type: Object, required: true },
  revision: { type: Number, required: true },
  context: Object,
})
const emit = defineEmits(['period', 'neighbor'])
const events = computed(() => props.mode === 'events')
const periodOptions = [...periods, { label: 'Даты вручную', value: 0 }]
const period = ref(props.hours)
function currentDays() {
  if (props.hours) return null
  const end = new Date(props.bounds.to)
  if (end.getHours() || end.getMinutes() || end.getSeconds() || end.getMilliseconds()) {
    return [new Date(props.bounds.from), end]
  }
  end.setDate(end.getDate() - 1)
  return [new Date(props.bounds.from), end]
}

const days = ref(currentDays())
const severity = ref('all')
const session = ref(props.context?.sessionId || '')
const eventName = ref('')
const operationId = ref('')
const search = ref('')
const active = ref(0)
const consoleText = ref(null)
const detail = ref(null)
const stackMode = ref('original')
const moreFilters = ref(false)
const detailFields = computed(() => detail.value?.event?.fields ?? detail.value?.exception?.fields ?? {})

watch(() => props.hours, value => { period.value = value })
watch(() => props.bounds, () => { days.value = currentDays() })
watch(() => props.context, value => { session.value = value?.sessionId || '' })

const sessionOptions = computed(() => [
  { label: 'Все сессии', value: '@all' },
  ...props.sessions.map(item => ({
    label: date(item.startedAt) + ' · ' + (label[item.kind] ?? item.kind) + ' · ' + item.sessionId,
    value: item.sessionId,
  })),
])

const filters = computed(() => ({
  ...props.bounds,
  type: events.value ? 'event' : 'log,exception',
  sessionId: session.value,
  eventName: events.value ? eventName.value.trim() : '',
  operationId: events.value ? operationId.value.trim() : '',
}))

const { data, busy, error, load } = useLoader(() => filters.value, async (filters, signal) => {
  // New records may be timestamped slightly ahead of the browser clock.
  const query = props.hours ? { ...filters, from: recentRange(props.hours).from, to: undefined } : filters
  const items = []
  let beforeSequence
  while (true) {
    const page = await api(props.path + '/records', { query: { ...query, order: 'desc', limit: 100, beforeSequence }, signal })
    items.push(...page.items)
    if (page.nextOffset == null) return items
    beforeSequence = page.items.at(-1).sequence
  }
}, [])

watch(() => props.revision, () => { void load({ quiet: true }) })

function isError(item) {
  return !!item.exception || ['ERROR', 'ASSERT'].includes(item.log?.level)
}

const logLines = computed(() => data.value
  .filter(item => events.value || severity.value === 'all' || isError(item))
  .map(item => {
    const prefix = item.log ? item.log.level.slice(0, 1)
      : item.event ? '[' + item.event.name + ']' : 'E [' + item.exception.type + ']'
    const content = item.log?.message ?? item.exception?.message ??
      item.event?.operationId ?? ''
    return { item, fields: [date(item.deviceAt), prefix, content] }
  }))

const matches = computed(() => {
  const value = search.value
  const hits = []
  const pattern = value ? new RegExp(value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'), 'giu') : null
  const lines = logLines.value.map(line => ({
    item: line.item,
    fields: line.fields.map(text => {
      if (!pattern) return [{ text }]
      const pieces = []
      let start = 0
      for (const match of text.matchAll(pattern)) {
        if (match.index > start) pieces.push({ text: text.slice(start, match.index) })
        pieces.push({ text: match[0], hit: hits.length })
        hits.push(line.item.recordId)
        start = match.index + match[0].length
      }
      if (start < text.length) pieces.push({ text: text.slice(start) })
      return pieces
    }),
  }))
  return { lines, hits, count: hits.length, query: search.value }
})

function scrollTo(selector) {
  const element = consoleText.value?.querySelector(selector)
  const viewport = consoleText.value?.closest('[data-record-viewport]')
  if (!element || !viewport) return
  const item = element.getBoundingClientRect()
  const window = viewport.getBoundingClientRect()
  if (item.top >= window.top && item.bottom <= window.bottom) return
  viewport.scrollTop += item.top - window.top - viewport.clientHeight / 3
}

async function revealMatch() {
  await nextTick()
  if (matches.value.count) scrollTo('mark[aria-current="true"]')
}

watch([search, severity, filters], () => {
  active.value = 0
  void revealMatch()
})
// Keep the selected occurrence when live batches prepend newer records.
watch(data, () => {
  const viewport = consoleText.value?.closest('[data-record-viewport]')
  if (!viewport) return
  const atTop = viewport.scrollTop === 0
  if (search.value && matches.value.count) {
    void revealMatch()
  } else if (atTop && !props.context) {
    nextTick(() => { viewport.scrollTop = 0 })
  }
})
watch(matches, (next, previous) => {
  if (next.query !== previous.query) return
  const id = previous.hits[active.value]
  const index = id == null ? -1 : next.hits.indexOf(id)
  active.value = index < 0 ? 0 : index + active.value - previous.hits.indexOf(id)
  if (active.value >= next.count) active.value = 0
})
watch(logLines, async (lines) => {
  if (!props.context || search.value || !lines.length) return
  const target = lines.findLast(line => line.item.sequence >= props.context.sequence) ?? lines[0]
  await nextTick()
  scrollTo('[data-sequence="' + target.item.sequence + '"]')
})

function step(direction) {
  const count = matches.value.count
  if (!count) return
  active.value = (active.value + direction + count) % count
  void revealMatch()
}

function changePeriod(value) {
  period.value = value
  if (value) emit('period', value)
}

function chooseDays(value) {
  if (!value?.[1]) return
  emit('period', 0, inclusiveDays(value))
}

function showDetail(item) {
  stackMode.value = item.restoredStack ? 'restored' : 'original'
  detail.value = item
}
</script>

<template>
  <div class="stack record-viewer">
    <div class="row record-controls">
      <m3e-form-field hide-subscript="always">
        <label slot="label" id="record-period-label" for="record-period">Период записей</label>
        <m3e-select id="record-period" aria-labelledby="record-period-label" :value.prop="String(period)"
          @change="changePeriod(Number($event.currentTarget.value))">
          <m3e-option v-for="item in periodOptions" :key="item.value" :value="String(item.value)">{{ item.label }}</m3e-option>
        </m3e-select>
      </m3e-form-field>
      <DateRangeField v-if="period === 0" v-model="days" hide-subscript="always" :max-date="new Date()" @update:model-value="chooseDays" />
      <m3e-form-field v-if="!events" hide-subscript="always">
        <label slot="label" id="log-filter-label" for="log-filter">Фильтр логов</label>
        <m3e-select id="log-filter" aria-labelledby="log-filter-label" :value.prop="severity" @change="severity = $event.currentTarget.value">
          <m3e-option value="all">Все</m3e-option>
          <m3e-option value="errors">Только ошибки</m3e-option>
        </m3e-select>
      </m3e-form-field>
      <m3e-form-field class="session-field" hide-subscript="always">
        <label slot="label" id="record-session-label" for="record-session">Сессия</label>
        <m3e-select id="record-session" aria-labelledby="record-session-label" :value.prop="session || '@all'"
          @change="session = $event.currentTarget.value === '@all' ? '' : $event.currentTarget.value ?? ''">
          <m3e-option v-for="item in sessionOptions" :key="item.value" :value="item.value">{{ item.label }}</m3e-option>
        </m3e-select>
      </m3e-form-field>
      <m3e-button v-if="events" :aria-expanded="moreFilters" @click="moreFilters = !moreFilters">
        <m3e-icon slot="icon" name="filter_list" variant="outlined" aria-hidden="true" />
        Фильтры событий
      </m3e-button>
    </div>

    <div v-if="events && moreFilters" class="row record-controls">
      <m3e-form-field hide-subscript="always">
        <label slot="label" for="event-name">Имя события</label>
        <input id="event-name" v-model.lazy="eventName" maxlength="128">
      </m3e-form-field>
      <m3e-form-field hide-subscript="always">
        <label slot="label" for="event-operation">ID операции</label>
        <input id="event-operation" v-model.lazy="operationId" maxlength="128">
      </m3e-form-field>
    </div>

    <div class="row row-between">
      <div class="record-search">
        <m3e-search-bar clearable clear-label="Очистить поиск" class="search-field">
          <m3e-icon slot="leading" name="search" variant="outlined" aria-hidden="true" />
          <input slot="input" v-model="search" type="search" maxlength="256" placeholder="Поиск по тексту" aria-label="Поиск по тексту"
            @keydown.arrow-up.prevent="step(-1)" @keydown.arrow-down.prevent="step(1)"
            @keydown.enter.stop.prevent="!$event.isComposing && step($event.shiftKey ? -1 : 1)">
        </m3e-search-bar>
        <m3e-icon-button variant="outlined" aria-label="Предыдущее совпадение" :disabled="!matches.count" @click="step(-1)">
          <m3e-icon name="keyboard_arrow_up" variant="rounded" />
        </m3e-icon-button>
        <m3e-icon-button variant="outlined" aria-label="Следующее совпадение" :disabled="!matches.count" @click="step(1)">
          <m3e-icon name="keyboard_arrow_down" variant="rounded" />
        </m3e-icon-button>
        <span v-if="search" class="record-count" role="status">
          {{ matches.count ? active + 1 : 0 }} из {{ matches.count }}
        </span>
      </div>
      <span class="muted">{{ timezone }}</span>
    </div>

    <m3e-callout v-if="error" variant="error" role="alert">{{ error }}</m3e-callout>
    <div class="record-window" data-record-viewport tabindex="0" role="region"
      :aria-label="events ? 'Текст событий' : 'Текст логов'">
      <div ref="consoleText">
        <m3e-loading-indicator v-if="busy && !matches.lines.length" aria-label="Загрузка записей" />
        <p v-else-if="!matches.lines.length && !error" class="muted">
          {{ events ? 'В этом периоде нет событий.' : 'В этом периоде нет логов по выбранным фильтрам.' }}
        </p>
        <div v-for="line in matches.lines" :key="line.item.recordId" class="record-line" :data-sequence="line.item.sequence">
          <pre><span v-for="(parts, field) in line.fields" :key="field"
            :class="{ 'record-time': field === 0, 'record-tag': field === 1, 'record-error': field === 1 && isError(line.item) }"
            ><template v-if="field">{{ '  ' }}</template><template v-for="(part, index) in parts" :key="index"
              ><mark v-if="part.hit != null" :aria-current="part.hit === active">{{ part.text }}</mark
              ><template v-else>{{ part.text }}</template></template></span></pre>
          <m3e-icon-button v-if="line.item.event || line.item.exception"
            :aria-label="line.item.event ? 'Сведения о событии' : 'Открыть стек исключения'" @click="showDetail(line.item)">
            <m3e-icon name="info" variant="outlined" />
          </m3e-icon-button>
        </div>
      </div>
    </div>

    <m3e-dialog :open.prop="!!detail" dismissible close-label="Закрыть" class="app-dialog" @closed="detail = null">
      <span slot="header">{{ events ? 'Сведения о событии' : 'Исключение' }}</span>
      <m3e-icon slot="close-icon" name="close" variant="rounded" />
      <div v-if="detail" class="stack">
        <dl class="details">
          <div><dt>Время устройства</dt><dd>{{ date(detail.deviceAt) }}</dd></div>
          <div><dt>Сессия</dt><dd>{{ detail.session.sessionId }}</dd></div>
          <div><dt>buildId</dt><dd>{{ detail.build.buildId }}</dd></div>
          <div v-if="detail.event"><dt>Версия схемы</dt><dd>{{ detail.event.schemaVersion }}</dd></div>
          <div v-if="detail.event?.operationId"><dt>ID операции</dt><dd>{{ detail.event.operationId }}</dd></div>
          <div v-if="detail.exception"><dt>Поток</dt><dd>{{ detail.exception.thread }}</dd></div>
        </dl>
        <template v-if="Object.keys(detailFields).length">
          <h2>Параметры</h2>
          <pre class="payload">{{ JSON.stringify(detailFields, null, 2) }}</pre>
        </template>
        <template v-if="detail.event">
          <h2>{{ detail.event.name }}</h2>
          <div class="row">
            <m3e-button variant="filled" @click="emit('neighbor', detail); detail = null">
              <m3e-icon slot="icon" name="arrow_forward" variant="rounded" aria-hidden="true" />К логам сессии
            </m3e-button>
          </div>
        </template>
        <template v-else>
          <h2>{{ detail.exception.type }}</h2>
          <p>{{ detail.exception.message }}</p>
          <div class="row">
            <span class="muted">{{ label[detail.retraceStatus] ?? detail.retraceStatus }}</span>
            <m3e-form-field v-if="detail.restoredStack">
              <label slot="label" id="stack-variant-label" for="stack-variant">Вариант стека</label>
              <m3e-select id="stack-variant" aria-labelledby="stack-variant-label" :value.prop="stackMode"
                @change="stackMode = $event.currentTarget.value">
                <m3e-option value="restored">Восстановленный стек</m3e-option>
                <m3e-option value="original">Исходный стек</m3e-option>
              </m3e-select>
            </m3e-form-field>
          </div>
          <m3e-callout v-if="detail.retraceError" variant="error">{{ detail.retraceError }}</m3e-callout>
          <pre class="payload">{{ stackMode === 'restored' ? detail.restoredStack : detail.exception.stack }}</pre>
          <dl v-if="detail.exception.device" class="details">
            <div v-for="[name, value] in deviceDetails(detail.exception.device)" :key="name"><dt>{{ name }}</dt><dd>{{ value }}</dd></div>
          </dl>
        </template>
      </div>
    </m3e-dialog>
  </div>
</template>

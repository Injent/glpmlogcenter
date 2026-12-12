<script setup>
import { computed, ref } from 'vue'
import RecordViewer from './RecordViewer.vue'
import { allPages, api, useDeadlineRefresh, useLoader, useProjectPath, useUpdates } from './api'
import { pageLabel, pageSize, usePage } from './pagination'
import { date, deviceDetails, deviceName, label, range, recentRange } from './format'

const projectPath = useProjectPath()
const props = defineProps({ device: { type: Object, required: true } })

const tab = ref('logs')
const hours = ref(1)
const bounds = ref(recentRange(hours.value))
const context = ref(null)
const commandId = ref('')
const path = projectPath + '/installations/' + encodeURIComponent(props.device.installationId)
const commands = useLoader(() => tab.value === 'commands' && path + '/commands', (url, signal) => allPages(url, { signal }), [])
const detail = useLoader(() => commandId.value && projectPath + '/commands/' + encodeURIComponent(commandId.value), (url, signal) => api(url, { signal }))
const audit = useLoader(() => tab.value === 'audit' && path + '/audit', (url, signal) => allPages(url, { signal }), [])
const sessions = useLoader(() => path + '/sessions', (url, signal) => allPages(url, { signal }), [])
const sessionDetails = computed(() => {
  const withSnapshot = sessions.data.value.find(session => session.device)
  return deviceDetails({ ...withSnapshot?.device, ...props.device.device })
})
const revision = ref(0)
useUpdates(() => ({ installationId: props.device.installationId, include: 'device' }), {
  logs() {
    revision.value++
    void sessions.load({ quiet: true })
  },
  device() {
    void commands.load({ quiet: true })
    void detail.load({ quiet: true })
    void audit.load({ quiet: true })
  },
})

useDeadlineRefresh(() => commands.data.value.reduce((next, command) =>
  ['waiting', 'uploading'].includes(command.status) ? Math.min(next, Date.parse(command.expiresAt)) : next, Infinity), () => {
  void commands.load({ quiet: true })
  void detail.load({ quiet: true })
})

function changePeriod(value, customBounds) {
  hours.value = value
  bounds.value = customBounds ?? recentRange(value)
  context.value = null
}

function openNeighbor(event) {
  context.value = { sessionId: event.session.sessionId, sequence: event.sequence }
  tab.value = 'logs'
}

const tabs = [
  { id: 'logs', label: 'Логи' }, { id: 'events', label: 'События' },
  { id: 'commands', label: 'Выгрузки' }, { id: 'audit', label: 'Журнал действий' },
]
const commandPage = usePage(commands.data)
const auditPage = usePage(audit.data)
</script>

<template>
  <div class="stack">
    <m3e-card variant="outlined">
      <div slot="content" class="stack">
        <div class="stack device-heading">
          <h2>{{ deviceName(device.device) }}</h2>
          <p class="muted break-text">{{ device.installationId }}</p>
        </div>
        <dl class="details">
          <div><dt>Версия</dt><dd>{{ device.build.versionName }} ({{ device.build.versionCode }})</dd></div>
          <div><dt>Последняя связь</dt><dd>{{ date(device.lastContact) }}</dd></div>
          <div v-for="[name, value] in sessionDetails" :key="name"><dt>{{ name }}</dt><dd>{{ value }}</dd></div>
        </dl>
      </div>
    </m3e-card>

    <m3e-tabs class="device-data-tabs" aria-label="Данные устройства" @change.self="tab = tabs[$event.currentTarget.selectedIndex]?.id ?? tab">
      <m3e-tab v-for="item in tabs" :key="item.id" :for="'device-data-' + item.id" :selected="tab === item.id">{{ item.label }}</m3e-tab>
      <m3e-tab-panel id="device-data-logs">
        <RecordViewer v-if="tab === 'logs'" mode="logs" :path="path" :sessions="sessions.data.value" :hours="hours"
          :bounds="bounds" :revision="revision" :context="context" @period="changePeriod" />
      </m3e-tab-panel>
      <m3e-tab-panel id="device-data-events">
        <RecordViewer v-if="tab === 'events'" mode="events" :path="path" :sessions="sessions.data.value" :hours="hours"
          :bounds="bounds" :revision="revision" @period="changePeriod" @neighbor="openNeighbor" />
      </m3e-tab-panel>
      <m3e-tab-panel id="device-data-commands">
        <div v-if="tab === 'commands'" class="stack">
          <m3e-callout v-if="commands.error.value" variant="error" role="alert">{{ commands.error.value }}</m3e-callout>
          <m3e-loading-indicator v-if="commands.busy.value && !commands.data.value.length" aria-label="Загрузка выгрузок" />
          <p v-else-if="!commands.data.value.length && !commands.error.value" class="muted">Выгрузок пока нет.</p>
          <div v-if="commandPage.rows.value.length" class="data-list upload-list" tabindex="0" role="region" aria-label="Таблица выгрузок">
            <div class="list-columns" aria-hidden="true">
              <span class="with-icon with-chip">Статус</span><span>Создан</span><span>Запрошенный период</span>
              <span>Принято</span><span>Фактический период</span>
            </div>
            <m3e-action-list variant="segmented" aria-label="Запросы выгрузки">
              <m3e-list-action v-for="item in commandPage.rows.value" :key="item.commandId" @click="commandId = item.commandId">
                <div class="list-row">
                  <span class="list-primary">
                    <m3e-icon name="download" variant="outlined" aria-hidden="true" />
                    <span>
                      <span class="sr-only">Статус: {{ label[item.status] }}</span>
                      <m3e-assist-chip variant="outlined" :inert.prop="true" aria-hidden="true">{{ label[item.status] }}</m3e-assist-chip>
                    </span>
                  </span>
                  <span><span class="sr-only">Создан: </span>{{ date(item.createdAt) }}</span>
                  <span><span class="sr-only">Запрошенный период: </span>{{ range(item.range) }}</span>
                  <span><span class="sr-only">Принято: </span>{{ item.acceptedCount }}</span>
                  <span><span class="sr-only">Фактический период: </span>{{ range(item.result?.range) }}</span>
                  <m3e-icon name="chevron_right" variant="rounded" aria-hidden="true" />
                </div>
              </m3e-list-action>
            </m3e-action-list>
          </div>
          <m3e-paginator v-if="commands.data.value.length > pageSize" :length="commands.data.value.length" :page-size="pageSize"
            :page-index="commandPage.page.value" :rangeLabelFormatter.prop="pageLabel" hide-page-size
            next-page-label="Следующая страница" previous-page-label="Предыдущая страница" @page="commandPage.page.value = $event.detail.pageIndex">
            <m3e-icon slot="previous-page-icon" name="chevron_left" variant="rounded" />
            <m3e-icon slot="next-page-icon" name="chevron_right" variant="rounded" />
          </m3e-paginator>
        </div>
      </m3e-tab-panel>
      <m3e-tab-panel id="device-data-audit">
        <div v-if="tab === 'audit'" class="stack">
          <m3e-callout v-if="audit.error.value" variant="error" role="alert">{{ audit.error.value }}</m3e-callout>
          <m3e-loading-indicator v-if="audit.busy.value" aria-label="Загрузка журнала" />
          <p v-else-if="!audit.data.value.length && !audit.error.value" class="muted">Действий пока нет.</p>
          <div v-if="auditPage.rows.value.length" class="data-list audit-list" tabindex="0" role="region" aria-label="Таблица действий операторов">
            <div class="list-columns" aria-hidden="true">
              <span class="with-icon">Действие</span><span>Время</span><span>Оператор</span>
            </div>
            <m3e-list variant="segmented" aria-label="Действия операторов">
              <m3e-list-item v-for="item in auditPage.rows.value" :key="item.id">
                <div class="list-row">
                  <span class="list-primary list-title">
                    <m3e-icon name="history" variant="outlined" aria-hidden="true" /><span>{{ label[item.action] ?? item.action }}</span>
                  </span>
                  <span><span class="sr-only">Время: </span>{{ date(item.occurredAt) }}</span>
                  <span><span class="sr-only">Оператор: </span>{{ item.actor }}</span>
                </div>
              </m3e-list-item>
            </m3e-list>
          </div>
          <m3e-paginator v-if="audit.data.value.length > pageSize" :length="audit.data.value.length" :page-size="pageSize"
            :page-index="auditPage.page.value" :rangeLabelFormatter.prop="pageLabel" hide-page-size
            next-page-label="Следующая страница" previous-page-label="Предыдущая страница" @page="auditPage.page.value = $event.detail.pageIndex">
            <m3e-icon slot="previous-page-icon" name="chevron_left" variant="rounded" />
            <m3e-icon slot="next-page-icon" name="chevron_right" variant="rounded" />
          </m3e-paginator>
        </div>
      </m3e-tab-panel>
    </m3e-tabs>

    <m3e-dialog :open.prop="!!commandId" dismissible close-label="Закрыть" class="app-dialog" @closed="commandId = ''">
      <span slot="header">Сведения о выгрузке</span>
      <m3e-icon slot="close-icon" name="close" variant="rounded" />
      <m3e-callout v-if="detail.error.value" variant="error" role="alert">{{ detail.error.value }}</m3e-callout>
      <m3e-loading-indicator v-else-if="!detail.data.value" aria-label="Загрузка сведений" />
      <dl v-else class="details">
        <div><dt>Статус</dt><dd>{{ label[detail.data.value.status] }}</dd></div>
        <div><dt>Типы записей</dt><dd>{{ detail.data.value.types.map(type => label[type]).join(', ') }}</dd></div>
        <div><dt>Запрошенный период</dt><dd>{{ range(detail.data.value.range) }}</dd></div>
        <div><dt>Доступный период</dt><dd>{{ range(detail.data.value.availableRange) }}</dd></div>
        <div><dt>Принято</dt><dd>{{ detail.data.value.acceptedCount }}</dd></div>
        <div><dt>Действует до</dt><dd>{{ date(detail.data.value.expiresAt) }}</dd></div>
        <div v-if="detail.data.value.result?.reason"><dt>Причина</dt><dd>{{ detail.data.value.result.reason }}</dd></div>
      </dl>
    </m3e-dialog>
  </div>
</template>

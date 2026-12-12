<script setup>
import { computed, ref, watch } from 'vue'
import '@m3e/web/dialog'
import '@m3e/web/tabs'
import { useRoute, useRouter } from 'vue-router'
import DevicePage from './DevicePage.vue'
import { allPages, api, useLoader, useProjectPath, useUpdates } from './api'
import { androidName, deviceName, trackingStatus } from './format'

const projectPath = useProjectPath()
const props = defineProps({ projectId: String, trackingId: String, installationId: String })
const emit = defineEmits(['page-title'])
const route = useRoute()
const router = useRouter()
const chosen = ref('')
const action = ref('')
const saving = ref(false)
const actionError = ref('')
const path = props.trackingId ? projectPath + '/tracking/' + encodeURIComponent(props.trackingId) : ''
const directPath = props.installationId ? projectPath + '/installations/' + encodeURIComponent(props.installationId) : ''

const summary = useLoader(() => path || directPath, (url, signal) => api(url, { signal }))
const devices = useLoader(
  () => path || (summary.data.value ? projectPath + '/installations' : ''),
  async (url, signal) => {
    if (!path) {
      const current = await allPages(url, { query: { userId: summary.data.value.userId }, signal })
      return { devices: current, latestId: props.installationId }
    }
    const [current, newest] = await Promise.all([
      allPages(url + '/installations', { signal }),
      api(url + '/records', { query: { limit: 1 }, signal }),
    ])
    return { devices: current, latestId: newest.items[0]?.installationId }
  },
)
const items = computed(() => {
  const { devices: installations = [], latestId } = devices.data.value ?? {}
  const latest = installations.find(item => item.installationId === latestId)
  return latest ? [latest, ...installations.filter(item => item !== latest)] : installations
})
const selected = computed(() => items.value.find(item => item.installationId === chosen.value))
const user = computed(() => summary.data.value)
const inactiveStatus = computed(() => user.value?.status === 'tracking' ? null : trackingStatus[user.value?.status])
watch(() => user.value?.userId, id => emit('page-title', id || ''))

watch(devices.data, value => {
  if (!value) return
  const ids = new Set(value.devices.map(item => item.installationId))
  if (ids.has(chosen.value)) return
  const requested = route.query.device
  const latest = ids.has(value.latestId) ? value.latestId : value.devices[0]?.installationId
  chosen.value = ids.has(requested) ? requested : latest ?? ''
}, { immediate: true })

watch(() => route.query.device, (id) => {
  if (items.value.some(item => item.installationId === id)) chosen.value = id
})

function select(id) {
  if (!id || id === chosen.value) return
  chosen.value = id
  void router.replace({ query: { ...route.query, device: id } })
}

function refresh(quiet = false) {
  void summary.load({ quiet })
  void devices.load({ quiet })
}

const revision = ref(0)
const deviceRevision = ref(0)
useUpdates(() => props.trackingId
  ? { trackingId: props.trackingId, include: 'device' }
  : { installationId: chosen.value || props.installationId, include: 'device' }, {
  logs() { revision.value++ },
  device() {
    deviceRevision.value++
    refresh(true)
  },
})

async function changeTracking() {
  if (saving.value) return
  saving.value = true
  actionError.value = ''
  try {
    const result = await api(action.value === 'stop' ? path + '/stop' : projectPath + '/tracking', {
      method: 'POST', body: action.value === 'start' ? { userId: user.value.userId } : undefined,
    })
    summary.data.value = result
    action.value = ''
    refresh()
  } catch (reason) {
    actionError.value = reason.message
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <section class="stack">
    <m3e-callout v-if="summary.error.value || devices.error.value" variant="error" role="alert">
      {{ summary.error.value || devices.error.value }}
    </m3e-callout>

    <div v-if="(items.length && selected) || (trackingId && user)" class="row tracking-actions">
      <m3e-tabs v-if="items.length && selected" variant="primary" aria-label="Устройства пользователя"
        @change.self="select(items[$event.currentTarget.selectedIndex]?.installationId)">
        <m3e-tab v-for="item in items" :key="item.installationId" :for="'device-' + item.installationId" :selected="chosen === item.installationId"
          :title="item.installationId" :aria-label="deviceName(item.device) + ' · ' + item.installationId">
          <m3e-icon slot="icon" name="mobile" variant="rounded" aria-hidden="true" />
          {{ deviceName(item.device) }} · {{ androidName(item.device) === '—' ? item.installationId.slice(-6) : androidName(item.device) }}
          <template v-if="items.some(other => other !== item && deviceName(other.device) === deviceName(item.device) && androidName(other.device) === androidName(item.device))">
            · {{ item.installationId.slice(-6) }}
          </template>
        </m3e-tab>
      </m3e-tabs>
      <template v-if="trackingId && user">
        <span v-if="inactiveStatus">
          <span class="sr-only">Статус: {{ inactiveStatus[0] }}</span>
          <m3e-assist-chip variant="outlined" :inert.prop="true" aria-hidden="true">{{ inactiveStatus[0] }}</m3e-assist-chip>
        </span>
        <m3e-button v-if="user.status === 'tracking'" variant="outlined" class="danger"
          @click="actionError = ''; action = 'stop'">Остановить отслеживание</m3e-button>
        <m3e-button v-else variant="filled" @click="actionError = ''; action = 'start'">
          <m3e-icon slot="icon" name="play_arrow" variant="rounded" aria-hidden="true" />Возобновить отслеживание
        </m3e-button>
      </template>
    </div>

    <m3e-callout v-if="!items.length && !summary.error.value && !devices.error.value && devices.data.value" variant="primary">
      У пользователя пока нет зарегистрированных устройств. Они появятся после обращения приложения к сервису.
    </m3e-callout>

    <template v-if="items.length && selected">
      <m3e-tab-panel v-for="item in items" :key="item.installationId" :id="'device-' + item.installationId" :hidden="chosen !== item.installationId">
        <DevicePage v-if="chosen === item.installationId" :device="item"
          :revision="revision" :device-revision="deviceRevision" />
      </m3e-tab-panel>
    </template>

    <m3e-dialog :open.prop="!!action" :dismissible="!saving" :disable-close="saving" close-label="Закрыть" class="app-dialog"
      @closed="action = ''">
      <span slot="header">{{ action === 'stop' ? 'Остановить отслеживание' : 'Возобновить отслеживание' }}</span>
      <m3e-icon slot="close-icon" name="close" variant="rounded" />
      <div class="stack">
        <p>{{ action === 'stop'
          ? 'Сервис остановит автоматический сбор для этого пользователя. Загруженные записи останутся доступны.'
          : 'Автоматическое отслеживание продолжится до ручной остановки.' }}</p>
        <m3e-callout v-if="actionError" variant="error" role="alert">{{ actionError }}</m3e-callout>
        <div class="row">
          <m3e-button :variant="action === 'stop' ? 'outlined' : 'filled'" :class="{ danger: action === 'stop' }"
            :disabled="saving" @click="changeTracking">{{ action === 'stop' ? 'Остановить' : 'Возобновить' }}</m3e-button>
          <m3e-button :disabled="saving" @click="action = ''">Отмена</m3e-button>
        </div>
      </div>
    </m3e-dialog>
  </section>
</template>

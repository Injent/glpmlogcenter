<script setup>
import { computed, ref, watch } from 'vue'
import '@m3e/web/dialog'
import { useRouter } from 'vue-router'
import { allPages, api, useLoader, useProjectPath, useUpdates } from './api'
import { date, trackingStatus } from './format'
import { pageLabel, pageSize, usePage } from './pagination'

const projectPath = useProjectPath()
const router = useRouter()
const search = ref('')
const visible = ref(false)
const userId = ref('')
const saving = ref(false)
const saveError = ref('')
const { data, busy, error, load } = useLoader(() => projectPath + '/tracking', (path, signal) => allPages(path, { signal }), [])
const filtered = computed(() => data.value.filter(item => item.userId.toLowerCase().includes(search.value.trim().toLowerCase())))
const { page, rows } = usePage(filtered)
watch(search, () => { page.value = 0 })
useUpdates(() => ({ tracking: 'all' }), { tracking: () => load({ quiet: true }) })

function userRoute(item) {
  return { name: 'tracked-user', params: { trackingId: item.trackingId } }
}

const editing = ref(null)
const uploadFrom = ref('')
const intervalSeconds = ref(60)

function localTime(iso) {
  const instant = new Date(iso)
  return new Date(instant.getTime() - instant.getTimezoneOffset() * 60000).toISOString().slice(0, 19)
}

function edit(item) {
  editing.value = item
  uploadFrom.value = localTime(item.uploadFrom)
  intervalSeconds.value = item.intervalSeconds
  saveError.value = ''
}

async function savePolicy() {
  if (saving.value || !editing.value) return
  saving.value = true
  saveError.value = ''
  try {
    const item = editing.value
    const from = uploadFrom.value === localTime(item.uploadFrom) ? item.uploadFrom : new Date(uploadFrom.value).toISOString()
    await api(projectPath + '/tracking/' + encodeURIComponent(item.trackingId) + '/policy', {
      method: 'PUT', body: { uploadFrom: from, intervalSeconds: intervalSeconds.value },
    })
    editing.value = null
    await load({ quiet: true })
  } catch (reason) {
    saveError.value = reason.message
  } finally {
    saving.value = false
  }
}

function closeForm() {
  visible.value = false
  editing.value = null
}

function showForm() {
  userId.value = ''
  uploadFrom.value = localTime(Date.now() - 86400000)
  intervalSeconds.value = 60
  saveError.value = ''
  visible.value = true
}

async function start() {
  if (!userId.value.trim() || saving.value) return
  saving.value = true
  saveError.value = ''
  try {
    const policy = { uploadFrom: new Date(uploadFrom.value).toISOString(), intervalSeconds: intervalSeconds.value }
    const item = await api(projectPath + '/tracking', { method: 'POST', body: { userId: userId.value.trim(), policy } })
    visible.value = false
    void router.push(userRoute(item))
  } catch (reason) {
    saveError.value = reason.message
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <section class="stack">
    <div class="row row-between">
      <m3e-search-bar clearable clear-label="Очистить поиск" class="search-field">
        <m3e-icon slot="leading" name="search" variant="outlined" aria-hidden="true" />
        <input slot="input" v-model="search" type="search" placeholder="Поиск по userId" aria-label="Поиск по userId">
      </m3e-search-bar>
      <m3e-button variant="filled" @click="showForm">
        <m3e-icon slot="icon" name="add" variant="rounded" aria-hidden="true" />Добавить отслеживание
      </m3e-button>
    </div>

    <m3e-callout v-if="error" variant="error" role="alert">{{ error }}</m3e-callout>
    <m3e-loading-indicator v-if="busy && !data.length" aria-label="Загрузка списка" />
    <p v-else-if="!rows.length && !error" class="muted">
      {{ search.trim() ? 'Пользователи не найдены.' : 'Список отслеживания пуст.' }}
    </p>
    <div v-if="rows.length" class="data-list tracking-list" tabindex="0" role="region" aria-label="Таблица отслеживания">
      <div class="list-columns" aria-hidden="true">
        <span class="with-icon">userId</span><span class="with-chip">Статус</span><span>Устройства</span><span>Записи</span>
        <span>Последняя связь</span>
      </div>
      <m3e-action-list variant="segmented" aria-label="Отслеживаемые пользователи">
        <m3e-list-action v-for="item in rows" :key="item.trackingId" @click="router.push(userRoute(item))">
          <div class="list-row">
            <span class="list-primary list-title">
              <m3e-icon name="person" variant="rounded" aria-hidden="true" /><span>{{ item.userId }}</span>
            </span>
            <span>
              <span class="sr-only">Статус: {{ trackingStatus[item.status]?.[0] ?? item.status }}</span>
              <m3e-assist-chip variant="outlined" :inert.prop="true" aria-hidden="true">{{ trackingStatus[item.status]?.[0] ?? item.status }}</m3e-assist-chip>
            </span>
            <span><span class="sr-only">Устройства: </span>{{ item.installationCount }}</span>
            <span><span class="sr-only">Записи: </span>{{ item.recordCount }}</span>
            <span><span class="sr-only">Последняя связь: </span>{{ date(item.lastContact) }}</span>
            <m3e-icon-button :aria-label="'Изменить выгрузку для ' + item.userId" title="Изменить выгрузку"
              @click.stop="edit(item)" @keydown.stop>
              <m3e-icon name="edit" variant="outlined" aria-hidden="true" />
            </m3e-icon-button>
          </div>
        </m3e-list-action>
      </m3e-action-list>
    </div>
    <m3e-paginator v-if="filtered.length > pageSize" :length="filtered.length" :page-size="pageSize" :page-index="page"
      :rangeLabelFormatter.prop="pageLabel" hide-page-size next-page-label="Следующая страница" previous-page-label="Предыдущая страница"
      @page="page = $event.detail.pageIndex">
      <m3e-icon slot="previous-page-icon" name="chevron_left" variant="rounded" />
      <m3e-icon slot="next-page-icon" name="chevron_right" variant="rounded" />
    </m3e-paginator>

    <m3e-dialog :open.prop="visible || !!editing" dismissible :disable-close="saving" close-label="Закрыть" class="app-dialog"
      @closed="closeForm">
      <span slot="header">{{ editing ? 'Выгрузка логов · ' + editing.userId : 'Добавить отслеживание' }}</span>
      <m3e-icon slot="close-icon" name="close" variant="rounded" />
      <form class="stack tracking-form" @submit.prevent="editing ? savePolicy() : start()">
        <m3e-form-field v-if="!editing">
          <label slot="label" for="tracked-user">userId</label>
          <input id="tracked-user" v-model="userId" required maxlength="256" autofocus>
        </m3e-form-field>
        <m3e-form-field>
          <label slot="label" for="upload-from">Выгружать с (местное время)</label>
          <input id="upload-from" v-model="uploadFrom" type="datetime-local" step="1" required>
        </m3e-form-field>
        <m3e-form-field>
          <label slot="label" for="upload-interval">Интервал в секундах</label>
          <input id="upload-interval" v-model.number="intervalSeconds" type="number" min="1" max="86400" required>
        </m3e-form-field>
        <p v-if="editing" class="muted">Устройства применят изменения при следующей попытке выгрузки. Уже полученные записи сохранятся.</p>
        <m3e-callout v-if="saveError" variant="error" role="alert">{{ saveError }}</m3e-callout>
        <div class="row">
          <m3e-button type="submit" variant="filled" :disabled="saving || (!editing && !userId.trim())">
            {{ editing ? 'Сохранить' : 'Начать отслеживание' }}
          </m3e-button>
          <m3e-button type="button" :disabled="saving" @click="closeForm">Отмена</m3e-button>
        </div>
      </form>
    </m3e-dialog>

  </section>
</template>

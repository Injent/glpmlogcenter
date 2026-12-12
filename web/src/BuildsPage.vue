<script setup>
import { computed, ref, watch } from 'vue'
import '@m3e/web/dialog'
import { allPages, useLoader } from './api'
import { date, label } from './format'
import { pageLabel, pageSize, usePage } from './pagination'

const props = defineProps({ projectId: String, mainProjectId: String })
const search = ref('')
const selected = ref(null)
const { data, busy, error, load } = useLoader(() => props.projectId || props.mainProjectId || 'glpm', async (_, signal) => {
  const request = allPages('/builds', { query: { projectId: props.projectId }, signal })
  if (!props.mainProjectId) return request
  const [legacy, project] = await Promise.all([
    request,
    allPages('/builds', { query: { projectId: props.mainProjectId }, signal }),
  ])
  return [...new Map([...legacy, ...project].map(item => [item.applicationId + ':' + item.buildId, item])).values()]
}, [])
const filtered = computed(() => {
  const value = search.value.trim().toLowerCase()
  return data.value.filter(item => [item.buildId, item.versionCode, item.versionName, item.applicationId]
    .some(field => String(field).toLowerCase().includes(value)))
})
const { page, rows } = usePage(filtered)
watch(search, () => { page.value = 0 })
</script>

<template>
  <section class="stack">
    <div class="row row-between">
      <m3e-search-bar clearable clear-label="Очистить поиск" class="search-field">
        <m3e-icon slot="leading" name="search" variant="outlined" aria-hidden="true" />
        <input slot="input" v-model="search" type="search" placeholder="Версия или buildId" aria-label="Версия или buildId">
      </m3e-search-bar>
      <m3e-button :disabled="busy" @click="load()">
        <m3e-icon slot="icon" name="refresh" variant="rounded" aria-hidden="true" />Обновить
      </m3e-button>
    </div>

    <m3e-callout v-if="error" variant="error" role="alert">{{ error }}</m3e-callout>
    <m3e-loading-indicator v-if="busy && !data.length" aria-label="Загрузка сборок" />
    <p v-else-if="!rows.length && !error" class="muted">{{ search.trim() ? 'Сборки не найдены.' : 'Сборок пока нет.' }}</p>
    <div v-if="rows.length" class="data-list build-list" tabindex="0" role="region" aria-label="Таблица сборок">
      <div class="list-columns" aria-hidden="true">
        <span class="with-icon">buildId</span><span>Приложение</span><span>Версия</span><span class="with-chip">Маппинг</span><span>Ожидают Retrace</span>
      </div>
      <m3e-action-list variant="segmented" aria-label="Сборки приложения">
        <m3e-list-action v-for="item in rows" :key="item.applicationId + ':' + item.buildId" @click="selected = item">
          <div class="list-row">
            <span class="list-primary list-title">
              <m3e-icon name="inventory_2" variant="rounded" aria-hidden="true" /><span>{{ item.buildId }}</span>
            </span>
            <span>{{ item.applicationId }} · {{ item.variant }}</span>
            <span><span class="sr-only">Версия: </span>{{ item.versionName }} ({{ item.versionCode }})</span>
            <span>
              <span class="sr-only">Маппинг: {{ label[item.mappingStatus] }}</span>
              <m3e-assist-chip variant="outlined" :inert.prop="true" aria-hidden="true">{{ label[item.mappingStatus] }}</m3e-assist-chip>
            </span>
            <span><span class="sr-only">Ожидают Retrace: </span>{{ item.waitingStacks }}</span>
            <m3e-icon name="chevron_right" variant="rounded" aria-hidden="true" />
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

    <m3e-dialog :open.prop="!!selected" dismissible close-label="Закрыть" class="app-dialog" @closed="selected = null">
      <span slot="header">Сведения о сборке</span>
      <m3e-icon slot="close-icon" name="close" variant="rounded" />
      <dl v-if="selected" class="details">
        <div><dt>Приложение</dt><dd>{{ selected.applicationId }}</dd></div>
        <div><dt>buildId</dt><dd>{{ selected.buildId }}</dd></div>
        <div><dt>Версия</dt><dd>{{ selected.versionName }} ({{ selected.versionCode }})</dd></div>
        <div><dt>Вариант</dt><dd>{{ selected.variant }}</dd></div>
        <div><dt>Статус маппинга</dt><dd>{{ label[selected.mappingStatus] }}</dd></div>
        <div><dt>Маппинг загружен</dt><dd>{{ date(selected.mappingAt) }}</dd></div>
        <div><dt>SHA-256</dt><dd>{{ selected.mappingSha256 || '—' }}</dd></div>
        <div><dt>Ошибки Retrace</dt><dd>{{ selected.failedStacks }}</dd></div>
      </dl>
    </m3e-dialog>
  </section>
</template>

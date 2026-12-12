<script setup>
import { computed, ref } from 'vue'
import { api, useLoader } from './api'

const props = defineProps({ projectId: { type: String, required: true } })
const { data: keys, busy, error, load } = useLoader(() => props.projectId,
  (id, signal) => api('/projects/' + encodeURIComponent(id) + '/keys', { signal }))
const copyStatus = ref('')
const copyError = ref('')
const serviceUrl = document.baseURI.replace(/\/$/, '')

const fields = computed(() => [
  { label: 'Адрес сервиса', value: serviceUrl },
  { label: 'ID проекта', value: props.projectId },
  ...(keys.value ? [
    { label: 'Ключ логов для Android SDK', value: keys.value.logs },
    { label: 'Ключ маппингов для Gradle-плагина', value: keys.value.mapping },
  ] : []),
])

async function copy(field) {
  copyStatus.value = ''
  copyError.value = ''
  try {
    await navigator.clipboard.writeText(field.value)
    copyStatus.value = 'Скопировано в буфер обмена'
  } catch {
    copyError.value = 'Выделите значение и скопируйте вручную.'
  }
}
</script>

<template>
  <section class="stack">
    <m3e-card variant="outlined">
      <div slot="content" class="stack">
        <h2>Подключение Android</h2>
        <p>Укажите эти значения и каталог хранения в блоке logcenter в Gradle. Для привязки устройства вызовите LogCenter.setUserId(userId).</p>
        <dl class="stack details credentials-list">
          <div v-for="field in fields" :key="field.label">
            <dt>{{ field.label }}</dt>
            <dd v-if="field.value" class="row">
              <code class="break-text">{{ field.value }}</code>
              <m3e-icon-button :aria-label="'Копировать ' + field.label.toLowerCase()" @click="copy(field)">
                <m3e-icon name="content_copy" variant="outlined" aria-hidden="true" />
              </m3e-icon-button>
            </dd>
            <dd v-else>Ключ недоступен</dd>
          </div>
        </dl>
        <m3e-loading-indicator v-if="busy" aria-label="Загрузка ключей" />
        <div v-if="error" class="stack">
          <m3e-callout variant="error" role="alert">{{ error }}</m3e-callout>
          <m3e-button variant="outlined" @click="load()">Повторить</m3e-button>
        </div>
        <m3e-callout v-if="copyError" variant="error" role="alert">{{ copyError }}</m3e-callout>
        <p v-if="copyStatus" class="muted" role="status">{{ copyStatus }}</p>
      </div>
    </m3e-card>
  </section>
</template>

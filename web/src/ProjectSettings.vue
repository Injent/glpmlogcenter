<script setup>
import { computed, ref } from 'vue'
import { api, useLoader } from './api'

const props = defineProps({
  projectId: { type: String, required: true },
  projectName: { type: String, required: true },
})
const emit = defineEmits(['deleted'])
const confirming = ref(false)
const confirmation = ref('')
const deleting = ref(false)
const deleteError = ref('')

function openDelete() {
  confirmation.value = ''
  deleteError.value = ''
  confirming.value = true
}

async function deleteProject() {
  if (deleting.value || confirmation.value !== props.projectName) return
  deleting.value = true
  deleteError.value = ''
  try {
    await api('/projects/' + encodeURIComponent(props.projectId), {
      method: 'DELETE', body: { name: confirmation.value },
    })
    confirming.value = false
    emit('deleted')
  } catch (reason) {
    deleteError.value = reason.message
  } finally {
    deleting.value = false
  }
}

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
    <m3e-card variant="outlined">
      <div slot="content" class="stack">
        <h2>Удаление проекта</h2>
        <p>Все ключи, сборки, устройства, настройки отслеживания и логи проекта будут удалены без возможности восстановления.</p>
        <div class="row">
          <m3e-button variant="outlined" class="delete-project" @click="openDelete">Удалить проект</m3e-button>
        </div>
      </div>
    </m3e-card>
    <m3e-dialog :open.prop="confirming" dismissible :disable-close="deleting" close-label="Закрыть" class="app-dialog"
      @closed="confirming = false">
      <span slot="header">Удалить проект и все его данные?</span>
      <m3e-icon slot="close-icon" name="close" variant="rounded" />
      <form class="stack project-form" @submit.prevent="deleteProject">
        <m3e-form-field>
          <label slot="label" for="confirm-name">Название проекта</label>
          <input id="confirm-name" v-model="confirmation" required autocomplete="off" autofocus aria-describedby="confirm-hint">
          <span id="confirm-hint" slot="hint" class="break-text">Введите «{{ projectName }}»</span>
        </m3e-form-field>
        <m3e-callout v-if="deleteError" variant="error" role="alert">{{ deleteError }}</m3e-callout>
        <div class="row">
          <m3e-button type="button" :disabled="deleting" @click="confirming = false">Отмена</m3e-button>
          <m3e-button type="submit" variant="filled" class="delete-project"
            :disabled="deleting || confirmation !== projectName">Удалить проект</m3e-button>
        </div>
      </form>
    </m3e-dialog>
  </section>
</template>

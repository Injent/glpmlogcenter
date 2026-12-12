<script setup>
import { computed, ref } from 'vue'
import '@m3e/web/dialog'
import { api } from './api'

const props = defineProps({
  projects: { type: Array, required: true },
  projectId: String,
  mainLabel: { type: String, required: true },
  busy: Boolean,
  error: String,
})
const emit = defineEmits(['select', 'refresh'])
const name = ref('')
const creating = ref(false)
const saving = ref(false)
const createError = ref('')
const label = computed(() => props.projects.find(item => item.id === props.projectId)?.name
  || (props.projectId ? 'Мобильный проект' : props.mainLabel))

function openCreate() {
  name.value = ''
  createError.value = ''
  creating.value = true
}

async function create() {
  if (!name.value.trim() || saving.value) return
  saving.value = true
  createError.value = ''
  try {
    const project = await api('/projects', { method: 'POST', body: { name: name.value.trim() } })
    creating.value = false
    emit('refresh')
    emit('select', project.id)
  } catch (reason) {
    createError.value = reason.message
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <div class="stack">
    <m3e-button variant="outlined" :aria-label="'Выбрать проект. Текущий: ' + label">
      <m3e-menu-trigger for="project-menu" class="project-menu-label">{{ label }}</m3e-menu-trigger>
      <m3e-icon slot="trailing-icon" name="keyboard_arrow_down" variant="rounded" aria-hidden="true" />
    </m3e-button>
    <m3e-menu id="project-menu" aria-label="Проекты">
      <m3e-menu-item-radio :checked="!projectId" @click="emit('select', '')">{{ mainLabel }}</m3e-menu-item-radio>
      <m3e-menu-item-radio v-for="project in projects" :key="project.id" :checked="project.id === projectId"
        @click="emit('select', project.id)">{{ project.name }}</m3e-menu-item-radio>
      <m3e-menu-item v-if="busy" disabled>Загрузка проектов…</m3e-menu-item>
      <m3e-menu-item v-if="error" @click="emit('refresh')">Повторить загрузку проектов</m3e-menu-item>
      <m3e-menu-item @click="openCreate()">
        <m3e-icon slot="icon" name="add" variant="rounded" aria-hidden="true" />Создать проект
      </m3e-menu-item>
    </m3e-menu>

    <m3e-dialog :open.prop="creating" dismissible :disable-close="saving" close-label="Закрыть" class="app-dialog"
      @closed="creating = false">
      <span slot="header">Создать проект</span>
      <m3e-icon slot="close-icon" name="close" variant="rounded" />
      <form class="stack" @submit.prevent="create">
        <m3e-form-field>
          <label slot="label" for="project-name">Название</label>
          <input id="project-name" v-model="name" required maxlength="80" autofocus>
        </m3e-form-field>
        <m3e-callout v-if="createError" variant="error" role="alert">{{ createError }}</m3e-callout>
        <m3e-button type="submit" variant="filled" :disabled="saving || !name.trim()">Создать</m3e-button>
      </form>
    </m3e-dialog>
  </div>
</template>

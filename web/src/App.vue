<script setup>
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { allPages, operator, restoreSession, signIn, signOut, useLoader } from './api'
import ProjectMenu from './ProjectMenu.vue'

const logoUrl = new URL('rcfh_logo64.webp', document.baseURI).href
const route = useRoute()
const router = useRouter()
const narrowScreen = window.matchMedia('(max-width: 48rem)')
const mobile = ref(narrowScreen.matches)
const drawerOpen = ref(!mobile.value)
const credential = ref('')
const showToken = ref(false)
const error = ref('')
const busy = ref(false)
const restoring = ref(true)
const restoreError = ref('')
const signingOut = ref(false)
const signOutError = ref('')
const mainProjectName = 'ГЛПМ Android'
const projectId = computed(() => route.params.projectId || '')
const projects = useLoader(() => operator.value, (_, signal) => allPages('/projects', { signal }), [])
const mainProject = computed(() => projects.data.value.find(item => item.name === mainProjectName))
const otherProjects = computed(() => projects.data.value.filter(item => item.id !== mainProject.value?.id))
const mainWorkspace = computed(() => !projectId.value || projectId.value === mainProject.value?.id)
const deviceDetailsPage = computed(() => ['tracked-user', 'installation'].includes(route.name))
const accountTitle = ref('')
watch(() => route.path, () => { accountTitle.value = '' })
const pageTitle = computed(() => {
  if (route.name === 'tracking') return 'Отслеживание'
  if (route.name === 'builds' || route.name === 'project-builds') return 'Сборки'
  if (route.name === 'settings' || route.name === 'project-settings') return 'Настройки'
  return accountTitle.value || 'Детали устройства'
})

const viewProps = computed(() => {
  switch (route.name) {
    case 'builds': return { mainProjectId: mainProject.value?.id }
    case 'settings': return { projectId: mainProject.value?.id }
    default: return {}
  }
})

const menu = computed(() => {
  if (!mainWorkspace.value) {
    const params = { projectId: projectId.value }
    return [
      { label: 'Сборки', icon: 'inventory_2', to: { name: 'project-builds', params }, current: route.name === 'project-builds' },
      { label: 'Настройки', icon: 'settings', to: { name: 'project-settings', params }, current: route.name === 'project-settings' },
    ]
  }
  return [
    { label: 'Отслеживание', icon: 'devices', to: { name: 'tracking' }, current: route.name === 'tracking' || deviceDetailsPage.value },
    { label: 'Сборки', icon: 'inventory_2', to: { name: 'builds' }, current: ['builds', 'project-builds'].includes(route.name) },
    { label: 'Настройки', icon: 'settings', to: { name: 'settings' }, current: ['settings', 'project-settings'].includes(route.name) },
  ]
})

function updateLayout(event) {
  mobile.value = event.matches
  drawerOpen.value = !event.matches
}

onMounted(() => narrowScreen.addEventListener('change', updateLayout))
onUnmounted(() => narrowScreen.removeEventListener('change', updateLayout))

async function restore() {
  restoring.value = true
  restoreError.value = ''
  try {
    await restoreSession()
  } catch (reason) {
    if (reason.status !== 401) restoreError.value = 'Не удалось проверить вход. Повторите попытку.'
  } finally {
    restoring.value = false
  }
}

void restore()

function navigate(to) {
  if (mobile.value) drawerOpen.value = false
  void router.push(to)
}

function selectProject(id) {
  navigate(id ? { name: 'project-builds', params: { projectId: id } } : { name: 'tracking' })
}

async function logout() {
  signingOut.value = true
  signOutError.value = ''
  try {
    await signOut()
  } catch (reason) {
    signOutError.value = reason.message
  } finally {
    signingOut.value = false
  }
}

async function submit() {
  if (!credential.value.trim() || busy.value) return
  error.value = ''
  busy.value = true
  try {
    await signIn(credential.value.trim())
    credential.value = ''
    showToken.value = false
  } catch (reason) {
    error.value = reason.message
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <m3e-theme density="-3" scheme="auto">
    <main v-if="restoring || restoreError" class="auth-page">
      <m3e-loading-indicator v-if="restoring" aria-label="Восстановление входа" />
      <div v-else class="stack">
        <m3e-callout variant="error" role="alert">{{ restoreError }}</m3e-callout>
        <m3e-button variant="filled" @click="restore()">Повторить</m3e-button>
      </div>
    </main>
    <main v-else-if="!operator" class="auth-page">
      <m3e-card variant="filled" class="auth">
        <form slot="content" class="stack" @submit.prevent="submit">
          <h1 class="service-brand">
            <img :src="logoUrl" alt="" width="24" height="24">
            Log-центр
          </h1>
          <m3e-form-field>
            <label slot="label" for="operator-token">Токен оператора</label>
            <input id="operator-token" v-model="credential" :type="showToken ? 'text' : 'password'" autocomplete="off" required>
            <m3e-icon-button slot="suffix" :aria-label="showToken ? 'Скрыть токен' : 'Показать токен'" @click="showToken = !showToken">
              <m3e-icon :name="showToken ? 'visibility_off' : 'visibility'" variant="outlined" aria-hidden="true" />
            </m3e-icon-button>
          </m3e-form-field>
          <m3e-callout v-if="error" variant="error" role="alert">{{ error }}</m3e-callout>
          <div class="row">
            <m3e-button type="submit" variant="filled" :disabled="busy || !credential.trim()">
              <m3e-icon slot="icon" name="login" variant="rounded" aria-hidden="true" />
              Войти
            </m3e-button>
            <m3e-loading-indicator v-if="busy" aria-label="Вход" />
          </div>
        </form>
      </m3e-card>
    </main>

    <div v-else class="workspace">
      <m3e-app-bar class="workspace-header" :size="mobile ? 'medium' : 'small'">
        <div slot="leading" class="workspace-leading">
          <m3e-icon-button v-if="mobile" aria-label="Открыть меню" aria-controls="console-drawer"
            :aria-expanded="drawerOpen" @click="drawerOpen = !drawerOpen">
            <m3e-icon name="menu" variant="rounded" aria-hidden="true" />
          </m3e-icon-button>
          <span class="service-brand">
            <img :src="logoUrl" alt="" width="24" height="24">
            <span class="workspace-service-name">Log-центр</span>
          </span>
        </div>
        <div v-if="deviceDetailsPage" slot="title">
          <h1 class="sr-only">{{ pageTitle }}</h1>
          <m3e-breadcrumb class="workspace-breadcrumb" aria-label="Путь к деталям устройства">
            <RouterLink :to="{ name: 'tracking' }" custom v-slot="{ href, navigate }">
              <m3e-breadcrumb-item :href="href" @click="navigate">Отслеживание</m3e-breadcrumb-item>
            </RouterLink>
            <m3e-breadcrumb-item current="page">{{ pageTitle }}</m3e-breadcrumb-item>
          </m3e-breadcrumb>
        </div>
        <h1 v-else slot="title" class="workspace-title">{{ pageTitle }}</h1>
        <div slot="trailing" class="row">
          <span class="workspace-operator">{{ operator }}</span>
          <m3e-button :disabled="signingOut" @click="logout()">
            <m3e-icon slot="icon" name="logout" variant="outlined" aria-hidden="true" />Выйти
          </m3e-button>
        </div>
      </m3e-app-bar>
      <m3e-drawer-container id="console-drawer" class="workspace-drawer" :start="drawerOpen"
        :start-mode="mobile ? 'over' : 'side'" @change.self="drawerOpen = $event.currentTarget.start">
        <nav slot="start" class="workspace-nav" aria-label="Разделы консоли">
          <m3e-icon-button v-if="mobile" aria-label="Закрыть меню" @click="drawerOpen = false">
            <m3e-icon name="close" variant="rounded" aria-hidden="true" />
          </m3e-icon-button>
          <ProjectMenu :projects="otherProjects" :project-id="mainWorkspace ? '' : projectId" :main-label="mainProjectName" :busy="projects.busy.value"
            :error="projects.error.value" @select="selectProject" @refresh="projects.load()" />
          <m3e-nav-menu>
            <m3e-nav-menu-item v-for="item in menu" :key="item.to.name" :selected="item.current"
              :aria-current="item.current ? 'page' : undefined" @click="navigate(item.to)">
              <m3e-icon slot="icon" :name="item.icon" variant="rounded" aria-hidden="true" />
              <span slot="label">{{ item.label }}</span>
            </m3e-nav-menu-item>
          </m3e-nav-menu>
        </nav>
        <m3e-content-pane :key="route.path" class="workspace-pane"
          :class="{ 'device-details-pane': deviceDetailsPage }">
          <main>
            <m3e-callout v-if="signOutError" variant="error" role="alert">{{ signOutError }}</m3e-callout>
            <template v-if="route.name === 'settings' && !mainProject">
              <m3e-loading-indicator v-if="projects.busy.value" aria-label="Загрузка проекта" />
              <m3e-callout v-else variant="error" role="alert">
                {{ projects.error.value || 'Проект «ГЛПМ Android» отсутствует.' }}
              </m3e-callout>
            </template>
            <RouterView v-else v-slot="{ Component }">
              <component :is="Component" v-if="Component" v-bind="viewProps" @page-title="accountTitle = $event" />
            </RouterView>
          </main>
        </m3e-content-pane>
      </m3e-drawer-container>
    </div>
  </m3e-theme>
</template>

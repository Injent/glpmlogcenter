import { createApp } from 'vue'
import { createRouter, createWebHistory } from 'vue-router'
import '@fontsource-variable/google-sans'
import '@m3e/web/app-bar'
import '@m3e/web/breadcrumb'
import '@m3e/web/button'
import '@m3e/web/callout'
import '@m3e/web/card'
import '@m3e/web/chips'
import '@m3e/web/content-pane'
import '@m3e/web/drawer-container'
import '@m3e/web/form-field'
import '@m3e/web/icon'
import '@m3e/web/icon-button'
import '@m3e/web/loading-indicator'
import '@m3e/web/menu'
import '@m3e/web/nav-menu'
import '@m3e/web/search'
import '@m3e/web/theme'
import './icons'
import './layout.css'
import App from './App.vue'

// Resolve once, before history navigation changes the document URL.
const base = document.querySelector('base')
base.href = document.baseURI
const router = createRouter({
  history: createWebHistory(new URL(base.href).pathname),
  routes: [
    { path: '/', name: 'projects', component: { render: () => null } },
    { path: '/projects/:projectId/tracking', name: 'tracking', component: () => import('./TrackingPage.vue') },
    { path: '/projects/:projectId/tracking/:trackingId', name: 'tracked-user', component: () => import('./UserPage.vue'), props: true },
    { path: '/projects/:projectId/installations/:installationId', name: 'installation', component: () => import('./UserPage.vue'), props: true },
    { path: '/projects/:projectId/builds', name: 'builds', component: () => import('./BuildsPage.vue'), props: true },
    { path: '/projects/:projectId/settings', name: 'settings', component: () => import('./ProjectSettings.vue') },
    { path: '/projects/:projectId', redirect: to => ({ name: 'tracking', params: to.params }) },
    { path: '/:pathMatch(.*)*', redirect: '/' },
  ],
})

createApp(App).use(router).mount('#app')

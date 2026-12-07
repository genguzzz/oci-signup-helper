import { createRouter, createWebHistory } from 'vue-router'
import LiveView from '@/views/LiveView.vue'
import TasksView from '@/views/TasksView.vue'
import HistoryView from '@/views/HistoryView.vue'
import PresetsView from '@/views/PresetsView.vue'
import VaultView from '@/views/VaultView.vue'
import SettingsView from '@/views/SettingsView.vue'
import SystemView from '@/views/SystemView.vue'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/', redirect: '/live' },
    { path: '/live', name: 'live', component: LiveView, meta: { title: '控制台' } },
    { path: '/tasks', name: 'tasks', component: TasksView, meta: { title: '任务' } },
    { path: '/history', name: 'history', component: HistoryView, meta: { title: '执行记录' } },
    { path: '/presets', name: 'presets', component: PresetsView, meta: { title: '预设' } },
    { path: '/vault', name: 'vault', component: VaultView, meta: { title: '资料库' } },
    { path: '/cards', redirect: { path: '/vault', query: { tab: 'cards' } } },
    { path: '/addresses', redirect: { path: '/vault', query: { tab: 'addresses' } } },
    { path: '/contacts', redirect: { path: '/vault', query: { tab: 'contacts' } } },
    { path: '/settings', name: 'settings', component: SettingsView, meta: { title: '设置' } },
    { path: '/system', name: 'system', component: SystemView, meta: { title: '系统' } },
    { path: '/:pathMatch(.*)*', redirect: '/live' },
  ],
})

/** 浏览器标签页标题用项目名 */
const APP_NAME = 'OCI Signup Helper'

router.afterEach((to) => {
  const title = to.meta?.title ? `${String(to.meta.title)} · ${APP_NAME}` : APP_NAME
  document.title = title
})

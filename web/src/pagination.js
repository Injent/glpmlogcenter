import { computed, ref, watch } from 'vue'
import '@m3e/web/list'
import '@m3e/web/paginator'

export const pageSize = 10

export function usePage(items) {
  const page = ref(0)
  watch(() => items.value.length, length => {
    page.value = Math.min(page.value, Math.max(0, Math.ceil(length / pageSize) - 1))
  })
  const rows = computed(() => items.value.slice(page.value * pageSize, (page.value + 1) * pageSize))
  return { page, rows }
}

export function pageLabel(index, size, length) {
  if (!length) return '0 записей'
  const start = index * size
  return (start + 1) + '–' + Math.min(start + size, length) + ' из ' + length
}

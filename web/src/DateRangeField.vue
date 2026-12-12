<script setup>
import { computed, useId } from 'vue'
import '@m3e/web/datepicker'

const props = defineProps({ modelValue: Array, maxDate: Date, hideSubscript: String })
const emit = defineEmits(['update:modelValue'])
const id = useId()
const formatter = new Intl.DateTimeFormat('ru-RU', { dateStyle: 'short' })
const caption = computed(() => props.modelValue?.[1]
  ? props.modelValue.map(value => formatter.format(value)).join(' — ')
  : '')

function changed(event) {
  const { rangeStart, rangeEnd } = event.currentTarget
  if (rangeStart && rangeEnd) emit('update:modelValue', [rangeStart, rangeEnd])
}
</script>

<template>
  <div>
    <m3e-form-field :hide-subscript="hideSubscript">
      <label slot="label" :for="id">Даты включительно</label>
      <input :id="id" :value="caption" readonly>
      <m3e-icon-button slot="suffix" aria-label="Открыть календарь периода">
        <m3e-icon name="calendar_month" variant="outlined" aria-hidden="true" />
        <m3e-datepicker-toggle :for="id + '-picker'" />
      </m3e-icon-button>
    </m3e-form-field>
    <m3e-datepicker :id="id + '-picker'" range variant="auto" label="Выберите период"
      :rangeStart.prop="modelValue?.[0] ?? null" :rangeEnd.prop="modelValue?.[1] ?? null" :maxDate.prop="maxDate ?? null"
      confirm-label="Применить" dismiss-label="Отмена" previous-month-label="Предыдущий месяц" next-month-label="Следующий месяц"
      @change="changed" />
  </div>
</template>

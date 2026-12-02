<template>
  <div class="relative" ref="dropdownRef">
    <button
      type="button"
      @click="toggleDropdown"
      class="flex items-center gap-1.5 rounded-lg px-2 py-1.5 text-sm font-medium text-gray-600 transition-colors hover:bg-gray-100 dark:text-gray-300 dark:hover:bg-dark-700"
      :title="buttonTitle"
      :aria-label="buttonTitle"
    >
      <Icon name="clock" size="sm" class="text-gray-500 dark:text-gray-400" />
      <span class="hidden sm:inline font-mono text-xs">{{ currentShortLabel }}</span>
      <Icon
        name="chevronDown"
        size="xs"
        class="text-gray-400 transition-transform duration-200"
        :class="{ 'rotate-180': isOpen }"
      />
    </button>

    <transition name="dropdown">
      <div
        v-if="isOpen"
        class="absolute right-0 z-50 mt-1 w-60 overflow-hidden rounded-lg border border-gray-200 bg-white shadow-lg dark:border-dark-700 dark:bg-dark-800"
      >
        <div class="border-b border-gray-100 px-3 py-2 text-xs font-medium text-gray-500 dark:border-dark-700 dark:text-gray-400">
          {{ t('common.timezone.title') }}
        </div>
        <button
          v-for="option in options"
          :key="option.value"
          type="button"
          @click="selectTimeZone(option.value)"
          class="flex w-full items-center justify-between gap-2 px-3 py-2 text-left text-sm text-gray-700 transition-colors hover:bg-gray-100 dark:text-gray-200 dark:hover:bg-dark-700"
          :class="{
            'bg-primary-50 text-primary-600 dark:bg-primary-900/20 dark:text-primary-400':
              option.value === currentSetting
          }"
        >
          <div class="min-w-0">
            <div class="truncate font-medium">{{ option.label }}</div>
            <div class="truncate text-xs text-gray-400 dark:text-gray-500">{{ option.sublabel }}</div>
          </div>
          <div class="flex flex-shrink-0 items-center gap-1.5">
            <span class="font-mono text-xs text-gray-400 dark:text-gray-500">{{ option.offset }}</span>
            <Icon
              v-if="option.value === currentSetting"
              name="check"
              size="sm"
              class="text-primary-500"
            />
          </div>
        </button>
      </div>
    </transition>
  </div>
</template>

<script setup lang="ts">
import { ref, computed, onMounted, onBeforeUnmount } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import {
  AUTO_TIMEZONE,
  DISPLAY_TIMEZONE_PRESETS,
  formatTimeZoneShortOffset,
  getBrowserTimeZone,
  getDisplayTimeZoneSetting,
  getEffectiveTimeZone,
  setDisplayTimeZoneSetting
} from '@/utils/timezone'

const { t } = useI18n()

const isOpen = ref(false)
const dropdownRef = ref<HTMLElement | null>(null)
const currentSetting = ref<string>(getDisplayTimeZoneSetting())

const browserTz = getBrowserTimeZone()

const options = computed(() =>
  DISPLAY_TIMEZONE_PRESETS.map((preset) => {
    const isAuto = preset.value === AUTO_TIMEZONE
    const effective = isAuto ? browserTz : preset.value
    return {
      value: preset.value,
      label: t(preset.labelKey),
      sublabel: effective,
      offset: formatTimeZoneShortOffset(effective)
    }
  })
)

const currentEffectiveTz = computed(() =>
  currentSetting.value === AUTO_TIMEZONE ? browserTz : currentSetting.value
)

const currentShortLabel = computed(() => formatTimeZoneShortOffset(currentEffectiveTz.value))

const buttonTitle = computed(() => {
  const effective = getEffectiveTimeZone()
  return `${t('common.timezone.title')}: ${effective} (${formatTimeZoneShortOffset(effective)})`
})

function toggleDropdown() {
  isOpen.value = !isOpen.value
}

function selectTimeZone(value: string) {
  if (value === currentSetting.value) {
    isOpen.value = false
    return
  }
  currentSetting.value = setDisplayTimeZoneSetting(value)
  isOpen.value = false
  // Reload so date filters, charts, and backend ?timezone= queries re-render in the chosen timezone
  window.location.reload()
}

function handleClickOutside(event: MouseEvent) {
  if (dropdownRef.value && !dropdownRef.value.contains(event.target as Node)) {
    isOpen.value = false
  }
}

onMounted(() => {
  document.addEventListener('click', handleClickOutside)
})

onBeforeUnmount(() => {
  document.removeEventListener('click', handleClickOutside)
})
</script>

<style scoped>
.dropdown-enter-active,
.dropdown-leave-active {
  transition: all 0.15s ease;
}

.dropdown-enter-from,
.dropdown-leave-to {
  opacity: 0;
  transform: scale(0.95) translateY(-4px);
}
</style>

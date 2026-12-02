import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import TimezoneSwitcher from '../TimezoneSwitcher.vue'
import { DISPLAY_TIMEZONE_STORAGE_KEY } from '@/utils/timezone'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key
  })
}))

const reload = vi.fn()

const mountSwitcher = () =>
  mount(TimezoneSwitcher, { global: { stubs: { Icon: true, transition: false } } })

const choose = async (wrapper: ReturnType<typeof mountSwitcher>, text: string) => {
  await wrapper.get('button').trigger('click')
  const option = wrapper.findAll('button').find((button) => button.text().includes(text))
  await option!.trigger('click')
  await flushPromises()
}

describe('TimezoneSwitcher', () => {
  beforeEach(() => {
    localStorage.clear()
    reload.mockReset()
    vi.stubGlobal('location', { ...window.location, reload })
  })

  afterEach(() => {
    localStorage.clear()
    vi.unstubAllGlobals()
  })

  it('persists Asia/Shanghai and reloads when switching from auto', async () => {
    const wrapper = mountSwitcher()

    await choose(wrapper, 'Asia/Shanghai')

    expect(localStorage.getItem(DISPLAY_TIMEZONE_STORAGE_KEY)).toBe('Asia/Shanghai')
    expect(reload).toHaveBeenCalledTimes(1)
  })

  it('does nothing when the already-active timezone is chosen again', async () => {
    localStorage.setItem(DISPLAY_TIMEZONE_STORAGE_KEY, 'Asia/Shanghai')
    const wrapper = mountSwitcher()

    await choose(wrapper, 'Asia/Shanghai')

    expect(reload).not.toHaveBeenCalled()
  })
})

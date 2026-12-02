import { afterEach, beforeEach, describe, expect, it } from 'vitest'

import {
  AUTO_TIMEZONE,
  DISPLAY_TIMEZONE_STORAGE_KEY,
  formatDateYMDInDisplayTimeZone,
  formatTimeZoneShortOffset,
  getDisplayTimeZoneOverride,
  getDisplayTimeZoneSetting,
  getEffectiveTimeZone,
  setDisplayTimeZoneSetting
} from '../timezone'
import { formatDateTime as formatOpsDateTime, formatHistoryLabel } from '@/views/admin/ops/utils/opsFormatters'
import { formatDateTime } from '../format'

describe('display timezone utilities', () => {
  beforeEach(() => {
    localStorage.clear()
  })

  afterEach(() => {
    localStorage.clear()
  })

  it('defaults to auto when nothing is stored', () => {
    expect(getDisplayTimeZoneSetting()).toBe(AUTO_TIMEZONE)
    expect(getDisplayTimeZoneOverride()).toBeUndefined()
  })

  it('persists valid IANA timezone and clears storage on auto', () => {
    expect(setDisplayTimeZoneSetting('Asia/Shanghai')).toBe('Asia/Shanghai')
    expect(localStorage.getItem(DISPLAY_TIMEZONE_STORAGE_KEY)).toBe('Asia/Shanghai')
    expect(getDisplayTimeZoneSetting()).toBe('Asia/Shanghai')
    expect(getDisplayTimeZoneOverride()).toBe('Asia/Shanghai')
    expect(getEffectiveTimeZone()).toBe('Asia/Shanghai')

    expect(setDisplayTimeZoneSetting(AUTO_TIMEZONE)).toBe(AUTO_TIMEZONE)
    expect(localStorage.getItem(DISPLAY_TIMEZONE_STORAGE_KEY)).toBeNull()
    expect(getDisplayTimeZoneOverride()).toBeUndefined()
  })

  it('falls back to auto for invalid stored timezone values', () => {
    localStorage.setItem(DISPLAY_TIMEZONE_STORAGE_KEY, 'Mars/Olympus')
    expect(getDisplayTimeZoneSetting()).toBe(AUTO_TIMEZONE)
    expect(getDisplayTimeZoneOverride()).toBeUndefined()
  })

  it('formats ops timestamps and YMD dates in the selected display timezone', () => {
    const iso = '2026-12-02T02:28:14Z'

    setDisplayTimeZoneSetting('Asia/Shanghai')
    expect(formatOpsDateTime(iso)).toBe('12-02 10:28:14')
    expect(formatHistoryLabel(iso, '24h')).toBe('12-02 10:28')
    expect(formatHistoryLabel(iso, '1h')).toBe('10:28')
    expect(formatDateYMDInDisplayTimeZone(new Date(iso))).toBe('2026-12-02')
    expect(formatDateTime(iso, undefined, 'en-GB')).toBe('02/12/2026, 10:28:14')

    setDisplayTimeZoneSetting('America/Los_Angeles')
    expect(formatOpsDateTime(iso)).toBe('12-01 18:28:14')
    expect(formatDateYMDInDisplayTimeZone(new Date(iso))).toBe('2026-12-01')
    expect(formatDateTime(iso, undefined, 'en-GB')).toBe('01/12/2026, 18:28:14')
  })

  it('formats short timezone offsets cleanly', () => {
    const winter = new Date('2026-12-01T00:00:00Z')
    expect(formatTimeZoneShortOffset('Asia/Shanghai', winter)).toBe('UTC+8')
    expect(formatTimeZoneShortOffset('UTC', winter)).toBe('UTC')
    expect(formatTimeZoneShortOffset('America/Los_Angeles', winter)).toBe('UTC-8')
  })
})

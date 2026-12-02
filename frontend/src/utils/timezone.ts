export const DISPLAY_TIMEZONE_STORAGE_KEY = 'display_timezone'
export const AUTO_TIMEZONE = 'auto'

export interface DisplayTimeZonePreset {
  value: string
  labelKey: string
}

export const DISPLAY_TIMEZONE_PRESETS: ReadonlyArray<DisplayTimeZonePreset> = [
  { value: 'Asia/Shanghai', labelKey: 'common.timezone.beijing' },
  { value: AUTO_TIMEZONE, labelKey: 'common.timezone.browser' },
  { value: 'UTC', labelKey: 'common.timezone.utc' },
  { value: 'America/Los_Angeles', labelKey: 'common.timezone.losAngeles' },
  { value: 'America/New_York', labelKey: 'common.timezone.newYork' },
  { value: 'Asia/Tokyo', labelKey: 'common.timezone.tokyo' },
  { value: 'Europe/London', labelKey: 'common.timezone.london' }
]

export function isValidTimeZone(tz: string): boolean {
  const trimmed = tz.trim()
  if (!trimmed) return false
  try {
    new Intl.DateTimeFormat('en-US', { timeZone: trimmed })
    return true
  } catch {
    return false
  }
}

export function getBrowserTimeZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'
  } catch {
    return 'UTC'
  }
}

export function getDisplayTimeZoneSetting(): string {
  try {
    const stored = globalThis.localStorage?.getItem(DISPLAY_TIMEZONE_STORAGE_KEY)?.trim()
    if (!stored || stored === AUTO_TIMEZONE) return AUTO_TIMEZONE
    if (isValidTimeZone(stored)) return stored
  } catch {
    // ignore storage errors
  }
  return AUTO_TIMEZONE
}

export function setDisplayTimeZoneSetting(value: string): string {
  const normalized = value.trim()
  const next =
    normalized === AUTO_TIMEZONE || !isValidTimeZone(normalized) ? AUTO_TIMEZONE : normalized
  try {
    if (next === AUTO_TIMEZONE) {
      globalThis.localStorage?.removeItem(DISPLAY_TIMEZONE_STORAGE_KEY)
    } else {
      globalThis.localStorage?.setItem(DISPLAY_TIMEZONE_STORAGE_KEY, next)
    }
  } catch {
    // ignore storage errors
  }
  return next
}

/**
 * Returns the explicit IANA timezone override when the user picked a fixed timezone,
 * or undefined when set to follow the browser's local timezone.
 */
export function getDisplayTimeZoneOverride(): string | undefined {
  const setting = getDisplayTimeZoneSetting()
  return setting === AUTO_TIMEZONE ? undefined : setting
}

/**
 * Returns the effective IANA timezone used for display and API date-range queries.
 */
export function getEffectiveTimeZone(): string {
  return getDisplayTimeZoneOverride() ?? getBrowserTimeZone()
}

export function formatTimeZoneShortOffset(tz: string, date: Date = new Date()): string {
  const resolved = tz === AUTO_TIMEZONE ? getBrowserTimeZone() : tz
  try {
    const parts = new Intl.DateTimeFormat('en-US', {
      timeZone: resolved,
      timeZoneName: 'shortOffset'
    }).formatToParts(date)
    const raw = parts.find((p) => p.type === 'timeZoneName')?.value || ''
    if (raw === 'GMT' || raw === 'UTC' || raw === 'GMT+0' || raw === 'GMT-0' || raw === 'UTC+0' || raw === 'UTC-0') {
      return 'UTC'
    }
    if (raw.startsWith('GMT')) return `UTC${raw.slice(3)}`
    if (raw) return raw
  } catch {
    // ignore
  }
  return resolved
}

export interface DateParts {
  year: string
  month: string
  day: string
  hour: string
  minute: string
  second: string
}

export function getDatePartsInDisplayTimeZone(date: Date): DateParts {
  const tz = getDisplayTimeZoneOverride()
  if (!tz) {
    return {
      year: String(date.getFullYear()),
      month: String(date.getMonth() + 1).padStart(2, '0'),
      day: String(date.getDate()).padStart(2, '0'),
      hour: String(date.getHours()).padStart(2, '0'),
      minute: String(date.getMinutes()).padStart(2, '0'),
      second: String(date.getSeconds()).padStart(2, '0')
    }
  }

  const parts = new Intl.DateTimeFormat('en-CA', {
    timeZone: tz,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23'
  }).formatToParts(date)

  const pick = (type: Intl.DateTimeFormatPartTypes) =>
    parts.find((p) => p.type === type)?.value ?? '00'
  const hourRaw = pick('hour')

  return {
    year: pick('year'),
    month: pick('month'),
    day: pick('day'),
    hour: hourRaw === '24' ? '00' : hourRaw,
    minute: pick('minute'),
    second: pick('second')
  }
}

export function formatDateYMDInDisplayTimeZone(date: Date): string {
  if (Number.isNaN(date.getTime())) return ''
  const parts = getDatePartsInDisplayTimeZone(date)
  return `${parts.year}-${parts.month}-${parts.day}`
}

export function formatLocaleDateTime(
  date: Date,
  locales?: Intl.LocalesArgument,
  options?: Intl.DateTimeFormatOptions
): string {
  const tz = options?.timeZone ?? getDisplayTimeZoneOverride()
  if (tz) {
    return date.toLocaleString(locales, { ...options, timeZone: tz })
  }
  return options ? date.toLocaleString(locales, options) : date.toLocaleString(locales)
}

export function formatLocaleTime(
  date: Date,
  locales?: Intl.LocalesArgument,
  options?: Intl.DateTimeFormatOptions
): string {
  const tz = options?.timeZone ?? getDisplayTimeZoneOverride()
  if (tz) {
    return date.toLocaleTimeString(locales, { ...options, timeZone: tz })
  }
  return options ? date.toLocaleTimeString(locales, options) : date.toLocaleTimeString(locales)
}

/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { z } from 'zod'

import { assessBaseUrlTrust } from '@/features/channels/lib/task-plugin-base-url'

import type { OwnedChannel, SupplierResult } from '../types'

export const PLATFORM_DISABLED_MESSAGE =
  'Disabled by the platform. Contact an administrator to re-enable this channel.'

// V7 isolation is reversible by the supplier. Only a platform hold blocks enabling.
export function isPlatformDisabled(channel?: OwnedChannel | null) {
  return (
    channel?.platform_blocked === true || channel?.service_state === 'blocked'
  )
}

const hostPattern =
  /^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?::[1-9][0-9]{0,4})?$/i
const ipv6Authority = /^\[[a-f0-9:.]+\](?::[1-9][0-9]{0,4})?$/

function validSupplierAuthority(value: string) {
  if (
    value.length > 260 ||
    (!hostPattern.test(value) && !ipv6Authority.test(value))
  ) {
    return false
  }
  // Parse bracketed addresses and ports without accepting a path or credentials.
  // The server independently checks literal addresses and every DNS answer.
  try {
    const url = new URL(`https://${value}`)
    const host = url.hostname
    if (host.length > 253 || host.endsWith('.localhost')) return false
    if (!host.startsWith('[') && !/^[0-9.]+$/.test(host)) return true
    if (/^(?:0\.|\[::\]|\[::ffff:|\[fe[89a-f]|\[ff|\[2002:)/.test(host)) {
      return false
    }
    return assessBaseUrlTrust(url.href)?.privateHost === false
  } catch {
    return false
  }
}

// Only an explicit empty list grants access to all eligible public hosts.
export function isSupplierHostList(value: unknown): value is string[] {
  return (
    Array.isArray(value) &&
    value.every(
      (host) => typeof host === 'string' && host !== '' && !/[,，\s]/.test(host)
    )
  )
}

export function parseHosts(input: string) {
  return [
    ...new Set(
      input
        .toLowerCase()
        .split(/[,，\s]+/)
        .filter(Boolean)
    ),
  ]
}

export const supplierGrantForm = z
  .object({
    enabled: z.boolean(),
    groups: z.array(z.string()),
    hosts: z.string(),
    cap: z.string(),
  })
  .superRefine((data, ctx) => {
    if (!data.enabled) return
    if (!data.groups.length || data.groups.length > 64) {
      ctx.addIssue({
        code: 'custom',
        path: ['groups'],
        message: 'Select 1–64 groups.',
      })
    }
    if (!/^[1-9]\d{0,3}$/.test(data.cap) || +data.cap > 1000) {
      ctx.addIssue({
        code: 'custom',
        path: ['cap'],
        message: 'Enter an integer from 1 to 1000.',
      })
    }
    const hosts = parseHosts(data.hosts)
    if (
      (data.hosts.trim() !== '' && hosts.length === 0) ||
      hosts.length > 128 ||
      hosts.some((host) => !validSupplierAuthority(host))
    ) {
      ctx.addIssue({
        code: 'custom',
        path: ['hosts'],
        message:
          'Enter up to 128 exact hostnames without schemes, paths or wildcards.',
      })
    }
  })

export function routeSchema(max: number, allowed: string[]) {
  return z.object({
    groups: z
      .array(z.string())
      .refine(
        (groups) =>
          groups.length > 0 &&
          groups.every((group) => allowed.includes(group)) &&
          new TextEncoder().encode(groups.join(',')).length <= 64,
        'Choose authorized groups within 64 bytes.'
      ),
    weight: z.number().int().min(1).max(max),
    priority: z.number().int().min(0).max(1).optional(),
  })
}

const launchReasons: Record<string, string> = {
  platform_blocked: PLATFORM_DISABLED_MESSAGE,
  price_missing: 'Model price missing. Ask the platform to set it.',
  probe_failed: 'Stream check failed. Check the key and deployment.',
  invalid_grant: 'Check the authorized groups, host and weight.',
  changed: 'Settings changed. Refresh and try again.',
  manual_review: 'Platform review required.',
  unsupported: 'This channel requires manual activation.',
  busy: 'Checks are busy. Try again later.',
  empty_pool: 'The first channel in a pool requires platform review.',
  sync_pending: 'Waiting for gateway synchronization.',
}

export function launchNotice(result?: SupplierResult) {
  const rows = result?.launches
  const launch = rows?.find(
    (item) => !['active', 'unchanged', 'paused'].includes(item.state)
  )
  if (!launch && rows?.length) {
    const ids = new Set(rows.map((row) => row.id))
    if (!result?.ids || result.ids.every((id) => ids.has(id))) return undefined
  }
  return launch?.reason && Object.hasOwn(launchReasons, launch.reason)
    ? launchReasons[launch.reason]
    : 'Activation was not confirmed. Check the channel status.'
}

const automationSchema = z.object({
  automation_state: z.string().optional(),
  automation_reason: z.string().optional(),
  automation_operation: z.string().optional(),
  share_alert_at: z.coerce.number().nonnegative().max(9999999999).optional(),
  protected_until: z.coerce.number().nonnegative().max(9999999999).optional(),
  cooldown_until: z.coerce.number().nonnegative().max(9999999999).optional(),
})
export function platformAutomation(raw: string) {
  if (
    !raw ||
    (!raw.includes('automation_state') &&
      !raw.includes('share_alert_at') &&
      !raw.includes('protected_until'))
  ) {
    return undefined
  }
  try {
    const result = automationSchema.safeParse(JSON.parse(raw))
    return result.success ? result.data : undefined
  } catch {
    return undefined
  }
}

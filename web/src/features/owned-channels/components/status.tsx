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
import { useTranslation } from 'react-i18next'

import { StatusBadge } from '@/components/status-badge'
import {
  CHANNEL_STATUS,
  CHANNEL_STATUS_CONFIG,
} from '@/features/channels/constants'
import { formatTimestamp } from '@/lib/format'

import {
  isPlatformDisabled,
  PLATFORM_DISABLED_MESSAGE,
} from '../lib/supplier-route'
import type { OwnedChannel, DisableReason } from '../types'

const states = {
  pending: ['Draft', 'neutral'],
  ready: ['Eligible for traffic', 'success'],
  paused: ['Paused by supplier', 'warning'],
  automatic: ['Automatically disabled', 'danger'],
  blocked: ['Disabled by platform', 'danger'],
} as const

const reasons = {
  authorization: 'Check key permissions and model access.',
  rate_limit: 'Upstream rate limit. Check concurrency and retry later.',
  billing: 'Check the upstream billing account.',
  no_keys: 'Enable a working key to restore capacity.',
  upstream: 'Upstream service error. Test again before resuming.',
  unknown: 'Run a connectivity test or contact the platform.',
} as const

export function DisableDetails({
  reason,
  at,
}: {
  reason?: DisableReason
  at?: number
}) {
  const { t } = useTranslation()
  if (!reason && !at) return null
  return (
    <div className='text-muted-foreground text-xs'>
      {reason && t(reasons[reason])} {at ? formatTimestamp(at) : ''}
    </div>
  )
}

export function ServiceStatus({ channel }: { channel: OwnedChannel }) {
  const { t } = useTranslation()
  const held = isPlatformDisabled(channel)
  let state = channel.service_state
  if (held) {
    state = 'blocked'
  } else if (
    state === 'paused' &&
    channel.automation_state &&
    channel.automation_state !== 'reduced'
  ) {
    state = 'automatic'
  }
  const [label, variant] = states[state] ?? states.pending
  return (
    <div className='space-y-1'>
      <StatusBadge variant={variant} label={t(label)} />
      {held && (
        <p className='text-muted-foreground max-w-48 text-xs whitespace-normal'>
          {t(PLATFORM_DISABLED_MESSAGE)}
        </p>
      )}
      {!held && channel.service_state !== 'ready' && (
        <DisableDetails
          reason={channel.disable_reason}
          at={channel.status_at}
        />
      )}
    </div>
  )
}

export function OwnedChannelStatus(props: { status: number }) {
  const { t } = useTranslation()
  const config =
    CHANNEL_STATUS_CONFIG[props.status as keyof typeof CHANNEL_STATUS_CONFIG] ??
    CHANNEL_STATUS_CONFIG[CHANNEL_STATUS.UNKNOWN]
  return <StatusBadge variant={config.variant} label={t(config.label)} />
}

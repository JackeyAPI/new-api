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
import { formatTimestamp } from '@/lib/format'

import type { AutomationStatus } from '../types'

const states: Record<string, string> = {
  braked: 'Emergency weight reduction',
  manual: 'Needs review',
  isolated: 'Rate limit cooldown',
  trial: 'Recovery trial',
  recovering: 'Gradual recovery',
  paused: 'Paused by monitor',
  reduced: 'Weight reduced',
}
const reasons: Record<string, string> = {
  rate_limit: 'Upstream rate limit',
  technical: 'High technical failure rate',
  credential_or_deployment: 'Check key or deployment',
  probe_deferred: 'Connectivity tests are busy; try again shortly',
  probe_failed: 'Stream check failed. Check the key and deployment.',
  insufficient_samples: 'Insufficient samples',
  review: 'Needs review',
  healthy: 'Healthy',
}

export function AutomationDetails(props: { status: AutomationStatus }) {
  const { t } = useTranslation()
  const status = props.status
  const now = Date.now() / 1000
  const state = status.automation_state
  const reason = status.automation_reason
  const protectedUntil = status.protected_until
  const cooldown = status.cooldown_until
  const alert = status.share_alert_at
  return (
    <>
      {state && (
        <div className='flex flex-wrap items-center gap-1'>
          <StatusBadge
            variant='warning'
            label={t(
              Object.hasOwn(states, state) ? states[state] : 'Needs review'
            )}
          />
          {reason &&
            Object.hasOwn(reasons, reason) &&
            reasons[reason] !== states[state] && (
              <span>{t(reasons[reason])}</span>
            )}
        </div>
      )}
      {!!cooldown && cooldown > now && (
        <p>
          {t('Cooldown until {{time}}', { time: formatTimestamp(cooldown) })}
        </p>
      )}
      {!!protectedUntil && protectedUntil > now && (
        <p>
          {t('Protection until {{time}}', {
            time: formatTimestamp(protectedUntil),
          })}
        </p>
      )}
      {!!alert && (
        <p className='text-warning'>
          {t(
            'Share rose by ≥10 percentage points in 5 minutes at {{time}}. No limit applied.',
            { time: formatTimestamp(alert) }
          )}
        </p>
      )}
    </>
  )
}

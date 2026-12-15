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
import type { TFunction } from 'i18next'

import { formatNumber } from '@/lib/format'

import type { OwnedProbeResult } from '../api'

type ProbeStatus = 'success' | 'error' | 'skipped' | 'incomplete'

export function ownedProbeStatus(result?: OwnedProbeResult): ProbeStatus {
  if (!result) return 'incomplete'
  if (result.failed) return 'error'
  if (result.skipped || result.skipped_reason) {
    return result.succeeded ? 'incomplete' : 'skipped'
  }
  if (
    result.total !== undefined &&
    (!result.total || result.succeeded !== result.total)
  ) {
    return 'incomplete'
  }
  // Older gateways only returned model, time and an optional error.
  return result.error || result.error_code ? 'error' : 'success'
}

export function probeReason(code: string | undefined, t: TFunction) {
  switch (code) {
    case 'busy':
      return t('Connectivity tests are busy; try again shortly')
    case 'budget_exhausted':
      return t(
        'Connectivity test request limit reached; use a smaller batch or retry in one minute'
      )
    case 'budget_unavailable':
      return t('Connectivity test budget unavailable; retry shortly')
    case 'batch_timeout':
      return t('The batch reached its time limit. Retry the skipped checks.')
    case 'canceled':
      return t('Operation cancelled')
    case 'timeout':
      return t('Connectivity test timed out')
    case 'network':
      return t('Connection failed')
    case 'rate_limit':
      return t('Upstream rate limit')
    case 'authentication':
      return t('Check key permissions and model access.')
    case 'deployment':
      return t('Check key or deployment')
    case 'invalid_response':
      return t('Invalid response')
    case 'upstream_http':
      return t('Upstream service error. Test again before resuming.')
  }
}

export function ownedProbeFeedback(
  result: OwnedProbeResult,
  t: TFunction,
  locale: string | undefined
) {
  const counts = result.total
    ? t('{{success}} succeeded, {{failed}} failed, {{skipped}} skipped', {
        success: formatNumber(result.succeeded, locale),
        failed: formatNumber(result.failed, locale),
        skipped: formatNumber(result.skipped, locale),
      })
    : undefined
  const reasons = [
    probeReason(result.error_code, t) || result.error,
    probeReason(result.skipped_reason, t),
  ]
  return {
    counts,
    message:
      [...new Set(reasons.filter(Boolean))].join(' · ') || t('Incomplete'),
  }
}

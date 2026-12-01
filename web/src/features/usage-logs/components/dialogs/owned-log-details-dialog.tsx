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
import { Database, Fingerprint, Timer } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { Dialog } from '@/components/dialog'
import { Button } from '@/components/ui/button'
import type { ChannelConsumption } from '@/features/owned-channels/types'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatTimestamp, formatUseTime } from '@/lib/format'

import { DetailRow, DetailSection } from './log-detail-layout'

export function OwnedLogDetails({ log }: { log: ChannelConsumption }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [open, setOpen] = useState(false)
  const count = (value: number | null) =>
    value == null ? '—' : formatNumber(value, locale)

  return (
    <>
      <Button
        type='button'
        variant='ghost'
        size='sm'
        onClick={() => setOpen(true)}
      >
        {t('Details')}
      </Button>
      {open && (
        <Dialog
          open
          onOpenChange={setOpen}
          title={t('Request details')}
          description={log.model_name}
          contentClassName='max-w-lg'
        >
          <div className='space-y-4'>
            <DetailSection
              label={t('Request')}
              icon={<Fingerprint />}
              iconTone='info'
            >
              <DetailRow
                label={t('Time')}
                value={formatTimestamp(log.created_at)}
              />
              <DetailRow label={t('Model')} value={log.model_name} mono />
              <DetailRow
                label={t('Request ID')}
                value={
                  <RequestIdentifier
                    value={log.request_id}
                    label={t('Request ID')}
                  />
                }
                mono
              />
              <DetailRow
                label={t('Upstream Request ID')}
                value={
                  <RequestIdentifier
                    value={log.upstream_request_id}
                    label={t('Upstream Request ID')}
                  />
                }
                mono
              />
            </DetailSection>
            <DetailSection label={t('Timing')} icon={<Timer />} iconTone='info'>
              <DetailRow
                label={t('Stream')}
                value={log.is_stream ? t('Stream') : t('Non-stream')}
              />
              <DetailRow
                label={t('Total time')}
                value={log.use_time == null ? '—' : formatUseTime(log.use_time)}
              />
              <DetailRow
                label={t('First token latency')}
                value={log.frt == null ? '—' : formatUseTime(log.frt / 1000)}
              />
            </DetailSection>
            <DetailSection
              label={t('Tokens')}
              icon={<Database />}
              iconTone='info'
            >
              <DetailRow
                label={t('Input Tokens')}
                value={count(log.prompt_tokens)}
              />
              <DetailRow
                label={t('Output Tokens')}
                value={count(log.completion_tokens)}
              />
              <DetailRow
                label={t('Cache Read Tokens')}
                value={count(log.cache_read_tokens)}
              />
              <DetailRow
                label={t('Cache Creation Tokens')}
                value={count(log.cache_creation_tokens)}
              />
              <DetailRow
                label={t('Reasoning Tokens')}
                value={count(log.reasoning_tokens)}
              />
            </DetailSection>
          </div>
        </Dialog>
      )}
    </>
  )
}

function RequestIdentifier({
  value,
  label,
}: {
  value: string | null
  label: string
}) {
  const { t } = useTranslation()
  if (!value) return '—'
  return (
    <span className='inline-flex max-w-full items-center gap-1'>
      <span className='min-w-0 break-all'>{value}</span>
      <CopyButton
        value={value}
        className='size-6 shrink-0'
        aria-label={t('Copy {{field}}', { field: label })}
      />
    </span>
  )
}

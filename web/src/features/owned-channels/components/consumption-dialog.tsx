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
import { useQuery } from '@tanstack/react-query'
import type { ColumnDef, PaginationState } from '@tanstack/react-table'
import { useId, useMemo, useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { Button } from '@/components/ui/button'
import { Field, FieldError, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatTimestampToDate } from '@/lib/format'
import { useAuthStore } from '@/stores/auth-store'

import { getOwnedChannelConsumption } from '../api'
import type {
  ChannelConsumption,
  ConsumptionFilters,
  OwnedChannel,
} from '../types'
import { ResultsTable } from './results-table'
import { StatementDialog } from './statement-dialog'

type ConsumptionDialogProps = {
  channel: OwnedChannel
  onClose: () => void
}

type FilterForm = {
  start: string
  end: string
  requestId: string
  model: string
}

export function ConsumptionDialog(props: ConsumptionDialogProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const id = useId()
  const [showStatement, setShowStatement] = useState(false)
  const userId = useAuthStore((state) => state.auth.user?.id)
  const [pagination, setPagination] = useState<PaginationState>({
    pageIndex: 0,
    pageSize: 20,
  })
  const [filters, setFilters] = useState<ConsumptionFilters>({})
  const form = useForm<FilterForm>({
    defaultValues: { start: '', end: '', model: '', requestId: '' },
  })
  const consumption = useQuery({
    queryKey: [
      'owned-channel-consumption',
      userId,
      props.channel.id,
      pagination,
      filters,
    ],
    enabled: !showStatement,
    queryFn: () =>
      getOwnedChannelConsumption(props.channel.id, pagination, filters),
  })
  const columns = useMemo<ColumnDef<ChannelConsumption>[]>(
    () => [
      {
        id: 'created_at',
        header: t('Created At'),
        cell: ({ row }) => formatTimestampToDate(row.original.created_at),
      },
      { accessorKey: 'model_name', header: t('Model') },
      {
        id: 'prompt_tokens',
        header: t('Input Tokens'),
        cell: ({ row }) => formatNumber(row.original.prompt_tokens, locale),
      },
      {
        id: 'completion_tokens',
        header: t('Output Tokens'),
        cell: ({ row }) => formatNumber(row.original.completion_tokens, locale),
      },
      {
        accessorKey: 'cache_read_tokens',
        header: t('Cache Read Tokens'),
        cell: ({ row }) =>
          row.original.cache_read_tokens == null
            ? '—'
            : formatNumber(row.original.cache_read_tokens, locale),
      },
      {
        accessorKey: 'cache_creation_tokens',
        header: t('Cache Creation Tokens'),
        cell: ({ row }) =>
          row.original.cache_creation_tokens == null
            ? '—'
            : formatNumber(row.original.cache_creation_tokens, locale),
      },
      {
        accessorKey: 'upstream_request_id',
        header: t('Upstream Request ID'),
        cell: ({ row }) => row.original.upstream_request_id ?? '—',
      },
    ],
    [locale, t]
  )

  function applyFilters(values: FilterForm) {
    const start = values.start
      ? Math.floor(Date.parse(values.start) / 1000)
      : undefined
    const end = values.end
      ? Math.floor(Date.parse(values.end) / 1000)
      : undefined
    if (start !== undefined && end !== undefined && end < start) {
      form.setError('end', { message: t('End time must be after start time') })
      return
    }
    setFilters({
      start_timestamp: start,
      end_timestamp: end,
      model_name: values.model.trim() || undefined,
      upstream_request_id: values.requestId.trim() || undefined,
    })
    setPagination((previous) => ({ ...previous, pageIndex: 0 }))
  }

  if (showStatement) {
    return (
      <StatementDialog
        channel={props.channel}
        onBack={() => setShowStatement(false)}
        onClose={props.onClose}
      />
    )
  }

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) props.onClose()
      }}
      title={t('Usage Logs')}
      description={props.channel.name}
      contentClassName='sm:max-w-4xl'
    >
      <div>
        <Button
          size='sm'
          variant='outline'
          onClick={() => setShowStatement(true)}
        >
          {t('Monthly usage statement')}
        </Button>
      </div>
      <form
        className='mb-4 grid gap-3 sm:grid-cols-3'
        onSubmit={form.handleSubmit(applyFilters)}
      >
        <Field>
          <FieldLabel htmlFor={`${id}-start`}>{t('Start Time')}</FieldLabel>
          <Input
            id={`${id}-start`}
            type='datetime-local'
            {...form.register('start')}
          />
        </Field>
        <Field data-invalid={Boolean(form.formState.errors.end)}>
          <FieldLabel htmlFor={`${id}-end`}>{t('End Time')}</FieldLabel>
          <Input
            id={`${id}-end`}
            type='datetime-local'
            aria-invalid={Boolean(form.formState.errors.end)}
            {...form.register('end')}
          />
          {form.formState.errors.end && (
            <FieldError>{form.formState.errors.end.message}</FieldError>
          )}
        </Field>
        <Field>
          <FieldLabel htmlFor={`${id}-model`}>{t('Model Name')}</FieldLabel>
          <Input id={`${id}-model`} {...form.register('model')} />
        </Field>
        <Field>
          <FieldLabel htmlFor={`${id}-request`}>
            {t('Upstream Request ID')}
          </FieldLabel>
          <Input
            id={`${id}-request`}
            maxLength={128}
            {...form.register('requestId')}
          />
        </Field>
        <div className='flex gap-2 sm:col-span-3'>
          <Button size='sm' type='submit'>
            {t('Apply Filters')}
          </Button>
          <Button
            size='sm'
            variant='outline'
            type='button'
            onClick={() => {
              form.reset()
              setFilters({})
              setPagination((previous) => ({ ...previous, pageIndex: 0 }))
            }}
          >
            {t('Clear')}
          </Button>
        </div>
      </form>
      {consumption.data?.count_capped && (
        <p role='status'>
          {t(
            'Showing the first 10,000 records. Narrow the time range to see more.'
          )}
        </p>
      )}
      <ResultsTable
        data={consumption.data?.items ?? []}
        total={consumption.data?.total ?? 0}
        pagination={pagination}
        onPaginationChange={setPagination}
        columns={columns}
        loading={consumption.isPending}
        failed={consumption.isError}
        onRetry={() => {
          void consumption.refetch()
        }}
        emptyTitle={t('No data available')}
      />
    </Dialog>
  )
}

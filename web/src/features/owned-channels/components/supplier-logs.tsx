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
import { Download, FileText } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Dialog } from '@/components/dialog'
import { Button } from '@/components/ui/button'
import { Field, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { useStatus } from '@/hooks/use-status'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import { useAuthStore } from '@/stores/auth-store'

import {
  type SupplierLogFilters,
  exportSupplierLogs,
  supplierLogDefaults,
  supplierLogPage,
  supplierLogParams,
  supplierLogStats,
} from '../lib/supplier-logs'
import { ResultsTable } from './results-table'
import { useLogColumns } from './supplier-log-columns'

export function SupplierLogs() {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const userId = useAuthStore((state) => state.auth.user?.id)
  return (
    <Dialog
      open={open}
      onOpenChange={setOpen}
      title={t('Channel logs')}
      trigger={
        <Button type='button' size='sm' variant='outline'>
          <FileText />
          {t('Channel logs')}
        </Button>
      }
      contentClassName='sm:max-w-[min(94vw,80rem)]'
      description={t(
        'Only your current channels are included. Token totals exclude error entries. Times use UTC+8.'
      )}
    >
      {open && <LogPanel key={userId} userId={userId} />}
    </Dialog>
  )
}

function useLogExport() {
  const { t } = useTranslation()
  const current = useRef<AbortController | null>(null)
  const [progress, setProgress] = useState<number | null>(null)
  useEffect(() => () => current.current?.abort(), [])
  async function start(filters: SupplierLogFilters) {
    if (current.current) return
    const controller = new AbortController()
    current.current = controller
    setProgress(0)
    try {
      const count = await exportSupplierLogs(
        filters,
        controller.signal,
        setProgress
      )
      toast.success(t('Exported {{count}} logs', { count }))
    } catch (error) {
      if (!controller.signal.aborted) {
        handleServerError(error, t('Incomplete log export. No file was saved.'))
      }
    } finally {
      current.current = null
      setProgress(null)
    }
  }
  return { start, progress, cancel: () => current.current?.abort() }
}

function LogPanel(props: { userId?: number }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const id = useId()
  const { status } = useStatus()
  const [defaults] = useState(supplierLogDefaults)
  const {
    register,
    handleSubmit,
    reset,
    formState: { isDirty },
  } = useForm({ defaultValues: defaults })
  const [{ filters, revision }, setApplied] = useState(() => ({
    filters: supplierLogParams(defaults, 365),
    revision: 0,
  }))
  const [pagination, setPagination] = useState({ pageIndex: 0, pageSize: 20 })
  const [validation, setValidation] = useState('')
  const exporter = useLogExport()
  const exporting = exporter.progress !== null
  const columns = useLogColumns()
  const queryKey = ['owned-channel-logs', props.userId, filters, revision]
  const common = { retry: false, gcTime: 0, refetchOnWindowFocus: false }
  const list = useQuery({
    ...common,
    queryKey: [...queryKey, 'page', pagination],
    queryFn: ({ signal }) => supplierLogPage(filters, pagination, signal),
  })
  const stats = useQuery({
    ...common,
    queryKey: [...queryKey, 'stat'],
    queryFn: ({ signal }) => supplierLogStats(filters, signal),
  })
  useEffect(() => {
    if (list.error) handleServerError(list.error, t('Failed to query logs'))
    if (stats.error) {
      handleServerError(stats.error, t('Failed to query statistics'))
    }
  }, [list.error, stats.error, t])
  function apply(input: typeof defaults) {
    if (exporting) return
    try {
      const next = supplierLogParams(input, status?.log_max_range_days || 365)
      reset(input)
      setValidation('')
      setApplied({ filters: next, revision: revision + 1 })
      setPagination((prev) => ({ ...prev, pageIndex: 0 }))
    } catch (error) {
      setValidation(
        error instanceof Error ? error.message : t('Invalid parameters')
      )
    }
  }
  const summary = [
    [t('Total'), stats.data?.total],
    [t('Error'), stats.data?.errors],
    [t('Input Tokens'), stats.data?.prompt_tokens],
    [t('Output Tokens'), stats.data?.completion_tokens],
  ] as const
  const fields = [
    ['start', t('Start Time'), { type: 'datetime-local', step: 1 }],
    ['end', t('End Time'), { type: 'datetime-local', step: 1 }],
    ['channel', t('Channel ID'), { inputMode: 'numeric' }],
    ['group', t('Group'), {}],
    ['model_name', t('Model'), { maxLength: 512 }],
    ['request_id', t('Request ID'), { maxLength: 64 }],
    ['upstream_request_id', t('Upstream Request ID'), { maxLength: 128 }],
  ] as const
  return (
    <div className='space-y-4'>
      <form noValidate onSubmit={handleSubmit(apply)} className='space-y-3'>
        <fieldset
          disabled={exporting}
          className='grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-4'
        >
          {fields.map(([name, label, props]) => (
            <Field key={name}>
              <FieldLabel htmlFor={id + name}>{label}</FieldLabel>
              <Input id={id + name} {...props} {...register(name)} />
            </Field>
          ))}
          <Field>
            <FieldLabel htmlFor={`${id}type`}>{t('Type')}</FieldLabel>
            <NativeSelect id={`${id}type`} {...register('type')}>
              <NativeSelectOption value='0'>
                {t('All Types')}
              </NativeSelectOption>
              <NativeSelectOption value='2'>{t('Consume')}</NativeSelectOption>
              <NativeSelectOption value='5'>{t('Error')}</NativeSelectOption>
            </NativeSelect>
          </Field>
        </fieldset>
        <div className='flex flex-wrap items-center gap-2'>
          <Button type='submit' size='sm' disabled={exporting}>
            {t('Search')}
          </Button>
          <Button
            type='button'
            size='sm'
            variant='outline'
            disabled={exporting}
            onClick={() => apply(supplierLogDefaults())}
          >
            {t('Reset')}
          </Button>
          {exporting ? (
            <Button
              type='button'
              className='ms-auto'
              variant='outline'
              size='sm'
              onClick={exporter.cancel}
            >
              {t('Cancel')} ({formatNumber(exporter.progress, locale)})
            </Button>
          ) : (
            status?.log_export_enabled !== false && (
              <Button
                type='button'
                className='ms-auto'
                size='sm'
                variant='outline'
                disabled={
                  isDirty || !!validation || list.isError || !list.data?.total
                }
                onClick={() => void exporter.start(filters)}
              >
                <Download />
                {t('Download CSV')}
              </Button>
            )
          )}
        </div>
        {validation ? (
          <div role='alert' className='text-destructive text-sm'>
            {validation}
          </div>
        ) : (
          isDirty && (
            <p className='text-muted-foreground text-xs'>
              {t('Search to apply changes before exporting.')}
            </p>
          )
        )}
      </form>
      {stats.isError ? (
        <p role='alert' className='text-destructive text-sm'>
          {t('Failed to query statistics')}
        </p>
      ) : (
        <dl className='bg-muted grid grid-cols-2 gap-3 rounded-lg p-3 sm:grid-cols-4'>
          {summary.map(([label, value]) => (
            <div key={label}>
              <dt className='text-muted-foreground text-xs'>{label}</dt>
              <dd className='font-semibold tabular-nums'>
                {formatNumber(value, locale)}
              </dd>
            </div>
          ))}
        </dl>
      )}
      <ResultsTable
        columns={columns}
        data={list.data?.items ?? []}
        total={list.data?.total ?? 0}
        pagination={pagination}
        onPaginationChange={setPagination}
        loading={list.isPending}
        failed={list.isError}
        onRetry={() => void list.refetch()}
        emptyTitle={t('No Logs Found')}
      />
    </div>
  )
}

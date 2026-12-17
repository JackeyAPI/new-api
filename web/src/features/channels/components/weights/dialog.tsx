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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Scale } from 'lucide-react'
import { useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Dialog } from '@/components/dialog'
import { Button } from '@/components/ui/button'
import { formatDateTimeStr, formatNumber } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { channelsQueryKeys } from '../../lib/channel-actions'
import type {
  WeightPlan,
  WeightRequest,
  WeightSnapshot,
} from '../../lib/channel-weights'
import { WeightEditor, type Selection } from './editor'
import { commitWeights, loadWeights, previewWeights } from './requests'
import { WeightPreview } from './rows'
import { useWeightLabels } from './use-weight-labels'

export function WeightButton(props: Selection & { disabled?: boolean }) {
  const { t } = useTranslation()
  const root = useAuthStore((s) => s.auth.user?.role === ROLE.SUPER_ADMIN)
  const [selection, setSelection] = useState<Selection>()
  if (!root) return null
  return (
    <>
      <Button
        size='sm'
        variant='outline'
        disabled={props.disabled}
        title={
          props.disabled
            ? t(
                'Some selected channels are hidden. Expand the tag or reselect visible channels.'
              )
            : undefined
        }
        onClick={() => setSelection(props)}
      >
        <Scale aria-hidden />
        {t('Batch weights')}
      </Button>
      {selection && (
        <WeightDialog {...selection} close={() => setSelection(undefined)} />
      )}
    </>
  )
}

function History(props: {
  source: WeightSnapshot
  busy: boolean
  onPreview: (body: WeightRequest) => void
}) {
  const { t } = useTranslation()
  const labels = useWeightLabels()
  if (!props.source.history.length) {
    return <p className='text-muted-foreground text-sm'>{t('No records')}</p>
  }
  return (
    <div className='divide-y'>
      {props.source.history.map((record, i) => (
        <div
          key={record.event_id}
          className='flex items-start justify-between gap-3 py-3'
        >
          <details className='min-w-0 text-sm'>
            <summary className='cursor-pointer break-words'>
              {formatDateTimeStr(new Date(record.created_at * 1000))} ·{' '}
              {record.username} · {labels[record.operation]} {record.value} ·{' '}
              {formatNumber(record.changes.length)}
            </summary>
            <ul className='text-muted-foreground mt-2 max-h-52 overflow-auto text-xs tabular-nums'>
              {record.changes.map((c) => (
                <li key={c.id}>
                  #{c.id} · {formatNumber(c.previous)} →{' '}
                  {formatNumber(c.weight)}
                </li>
              ))}
            </ul>
          </details>
          {i === 0 && record.operation !== 'undo' && !record.undo_of && (
            <Button
              size='sm'
              variant='outline'
              disabled={props.busy}
              onClick={() =>
                props.onPreview({
                  revision: props.source.revision,
                  operation: 'undo',
                  undo_of: record.event_id,
                })
              }
            >
              {t('Preview undo')}
            </Button>
          )}
        </div>
      ))}
    </div>
  )
}

function WeightDialog(props: Selection & { close: () => void }) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const [history, setHistory] = useState(false)
  const [preview, setPreview] = useState<{
    request: WeightRequest
    plan: WeightPlan
  }>()
  const lock = useRef(false)
  const snapshot = useQuery({
    queryKey: ['channel-weight-snapshot'],
    queryFn: loadWeights,
    retry: false,
    staleTime: 'static',
    gcTime: 0,
  })
  const plan = useMutation({
    mutationFn: previewWeights,
    retry: false,
    onSuccess: (result, request) => setPreview({ plan: result, request }),
    onError: (e) => handleServerError(e),
    onSettled: () => {
      lock.current = false
    },
  })
  const commit = useMutation({
    mutationFn: (data: { request: WeightRequest; plan: WeightPlan }) =>
      commitWeights(data.request, data.plan.preview_token),
    retry: false,
    onSuccess: () => {
      toast.success(t('Channel weights updated'))
      void client.invalidateQueries({ queryKey: channelsQueryKeys.all })
      props.close()
    },
    onError: (e) => {
      handleServerError(e)
      setPreview(undefined)
    },
    onSettled: () => {
      lock.current = false
    },
  })
  const busy = plan.isPending || commit.isPending
  const onPreview = (request: WeightRequest) => {
    if (lock.current) return
    lock.current = true
    plan.mutate(request)
  }
  function apply() {
    if (
      lock.current ||
      !preview?.plan.preview_token ||
      !preview.plan.changes.length
    ) {
      return
    }
    lock.current = true
    commit.mutate(preview)
  }
  const canApply = Boolean(
    preview?.plan.changes.length && preview.plan.preview_token
  )
  const undo = preview?.request.operation === 'undo'
  return (
    <Dialog
      open
      title={t('Batch weights')}
      contentClassName='sm:max-w-4xl'
      initialFocus={false}
      onOpenChange={(open) => {
        if (!open && !busy) props.close()
      }}
      showCloseButton={!busy}
      footer={
        <>
          {preview && (
            <Button
              variant='outline'
              disabled={busy}
              onClick={() => setPreview(undefined)}
            >
              {t('Back')}
            </Button>
          )}
          {!preview && !props.initial.owner && (
            <Button
              variant='outline'
              disabled={busy}
              onClick={() => setHistory(!history)}
            >
              {history ? t('Edit') : t('History')}
            </Button>
          )}
          {preview && (
            <Button disabled={busy || !canApply} onClick={apply}>
              {undo ? t('Confirm undo') : t('Apply changes')}
            </Button>
          )}
        </>
      }
    >
      {(snapshot.isFetching || busy) && (
        <p role='status' className='text-muted-foreground text-sm'>
          {t('Loading...')}
        </p>
      )}
      {(snapshot.isError || plan.isError || commit.isError) && !busy && (
        <div
          role='alert'
          className='text-destructive flex items-center gap-2 text-sm'
        >
          {t('Reload to verify current weights before continuing.')}
          <Button
            size='sm'
            variant='outline'
            disabled={snapshot.isFetching}
            onClick={() => {
              plan.reset()
              commit.reset()
              void snapshot.refetch()
            }}
          >
            {t('Reload')}
          </Button>
        </div>
      )}
      {snapshot.data &&
        !snapshot.isError &&
        !plan.isError &&
        !commit.isError &&
        !snapshot.isFetching && (
          <>
            {!preview && history && (
              <History
                source={snapshot.data}
                busy={busy}
                onPreview={onPreview}
              />
            )}
            <WeightEditor
              {...props}
              hidden={history || !!preview}
              busy={busy}
              source={snapshot.data}
              onPreview={onPreview}
            />
            {preview && (
              <WeightPreview source={snapshot.data} plan={preview.plan} />
            )}
          </>
        )}
    </Dialog>
  )
}

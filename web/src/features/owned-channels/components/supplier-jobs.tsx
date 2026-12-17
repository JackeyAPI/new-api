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
import { ListChecks, Loader2 } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Dialog } from '@/components/dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Progress } from '@/components/ui/progress'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { useAuthStore } from '@/stores/auth-store'

import { useSupplierJob, type JobOutcome } from '../hooks/use-supplier-job'
import { probeReason } from '../lib/probe-result'

export function SupplierJobs() {
  const owner = useAuthStore((state) => state.auth.user?.id)
  return owner ? <JobPanel owner={owner} key={owner} /> : null
}

function JobPanel(props: { owner: number }) {
  // Keep both followers alive outside the dialog. Reopening the panel never
  // resubmits the task, and changing accounts unmounts both observers.
  const tests = useSupplierJob(props.owner, 'test')
  const balances = useSupplierJob(props.owner, 'update_balance')
  const { t } = useTranslation()
  const busy = [tests, balances].some(
    (job) => job.busy && !job.progress.isError
  )
  return (
    <Dialog
      title={t('Channel tasks')}
      description={t(
        'These tasks include your channels outside the current filters. Closing this panel does not stop them.'
      )}
      trigger={
        <Button variant='outline'>
          {busy ? (
            <Loader2 className='animate-spin' aria-hidden />
          ) : (
            <ListChecks aria-hidden />
          )}
          {t('Channel tasks')}
        </Button>
      }
      bodyClassName='space-y-3'
    >
      <JobCard job={tests} />
      <JobCard job={balances} />
    </Dialog>
  )
}

const statusText = {
  pending: 'Queued',
  running: 'Running',
  succeeded: 'Completed',
  failed: 'Task failed',
}

function JobCard(props: { job: ReturnType<typeof useSupplierJob> }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const job = props.job
  const [confirm, setConfirm] = useState(false)
  const title =
    job.kind === 'test' ? t('Test All Channels') : t('Update All Balances')
  const task = job.progress.data
  let status = job.busy ? t('Loading...') : null
  if (task) status = t(statusText[task.status])
  const state = task?.state
  const summary =
    task?.result ??
    (state?.failed !== undefined && state.queried !== undefined
      ? { ...state, failed: state.failed, queried: state.queried }
      : null)
  return (
    <section
      aria-label={title}
      className='space-y-2 rounded-lg border p-3 text-sm'
    >
      <div className='flex items-center justify-between gap-3'>
        <h3 className='font-medium'>{title}</h3>
        <Button size='sm' disabled={job.busy} onClick={() => setConfirm(true)}>
          {t('Start')}
        </Button>
      </div>
      {job.missing && (
        <p role='alert' className='text-muted-foreground'>
          {t('Unavailable')}
        </p>
      )}
      {!job.missing && job.progress.isError && (
        <Alert className='gap-2'>
          <AlertDescription>
            {t('Progress unavailable. Retry to check the same task.')}
          </AlertDescription>
          <div className='flex flex-wrap justify-end gap-2'>
            <Button
              size='sm'
              variant='ghost'
              disabled={job.progress.isFetching}
              onClick={job.ignore}
            >
              {t('Ignore')}
            </Button>
            <Button
              size='sm'
              variant='outline'
              disabled={job.progress.isFetching}
              onClick={() => void job.progress.refetch()}
            >
              {t('Retry')}
            </Button>
          </div>
        </Alert>
      )}
      {!job.progress.isError && status && (
        <>
          <div
            className='text-muted-foreground flex items-center justify-between gap-2 text-xs'
            aria-live='polite'
          >
            {status}
            {state && (
              <span className='tabular-nums'>
                {formatNumber(state.processed, locale)} /{' '}
                {formatNumber(state.total, locale)}
              </span>
            )}
          </div>
          {state && <Progress aria-label={title} value={state.progress} />}
          {task?.status === 'failed' && task.error && (
            <p role='alert' className='text-destructive break-words'>
              {t(task.error, { skipInterpolation: true })}
            </p>
          )}
          {summary && <Results result={summary} />}
        </>
      )}
      <ConfirmDialog
        title={title}
        open={confirm}
        onOpenChange={setConfirm}
        disabled={job.busy}
        isLoading={job.start.isPending}
        desc={
          job.kind === 'test'
            ? t(
                'Test all eligible channels? Multi-key channels may send multiple requests. Upstream charges may apply.'
              )
            : t(
                'Refresh balances for all enabled channels? Unsupported channels will be skipped.'
              )
        }
        handleConfirm={() =>
          job.start.mutate(undefined, { onSuccess: () => setConfirm(false) })
        }
      />
    </section>
  )
}

const jobReasons: Record<string, string> = {
  unsupported: 'Unsupported operation',
  disabled: 'Disabled',
  deleted: 'Channel deleted',
  configuration: 'Invalid parameters',
  observation_not_saved: 'Failed to save',
}

function Results(props: { result: JobOutcome }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const result = props.result
  const checks = result.checks
  const counts = (success: number, failed: number, skipped: number) =>
    t('{{success}} succeeded, {{failed}} failed, {{skipped}} skipped', {
      success: formatNumber(success, locale),
      failed: formatNumber(failed, locale),
      skipped: formatNumber(skipped, locale),
    })
  return (
    <div className='space-y-1 text-xs break-words'>
      <p className='font-medium'>
        {counts(
          result.succeeded ?? Math.max(0, result.queried - result.failed),
          result.failed,
          result.skipped ?? 0
        )}
      </p>
      {checks && checks.total > 0 && (
        <p className='text-muted-foreground'>
          {t('Requests')} ·{' '}
          {counts(checks.succeeded, checks.failed, checks.skipped)}
        </p>
      )}
      {Object.entries(result.reasons ?? {}).map(([code, n]) => (
        <p key={code}>
          {probeReason(code, t) ??
            t(
              Object.hasOwn(jobReasons, code) ? jobReasons[code] : 'Other'
            )}{' '}
          · {formatNumber(n, locale)}
        </p>
      ))}
      {result.failed_ids?.length ? (
        <p className='text-destructive'>
          {t('Failed')} · {result.failed_ids.map((id) => `#${id}`).join(', ')}
        </p>
      ) : null}
      {result.skipped_ids?.length ? (
        <p className='text-warning'>
          {t('Skipped')} · {result.skipped_ids.map((id) => `#${id}`).join(', ')}
        </p>
      ) : null}
      {result.truncated && (
        <p className='text-muted-foreground'>
          {t('Only the first 256 IDs per category are shown.')}
        </p>
      )}
    </div>
  )
}

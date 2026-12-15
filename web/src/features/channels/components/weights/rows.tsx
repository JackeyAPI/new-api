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
import { useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { Button } from '@/components/ui/button'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { formatNumber, formatPercent } from '@/lib/format'

import {
  names,
  samePriorityShares,
  type WeightItem,
  type WeightPlan,
  type WeightSnapshot,
} from '../../lib/channel-weights'

const pageSize = 20

export function WeightRows(props: {
  rows: WeightItem[]
  extra?: StaticDataTableColumn<WeightItem>[]
  summary?: ReactNode
  empty?: string
}) {
  const { t } = useTranslation()
  const [page, setPage] = useState(0)
  const last = Math.max(0, Math.ceil(props.rows.length / pageSize) - 1)
  const current = Math.min(page, last)
  return (
    <div className='space-y-2'>
      <div className='flex flex-wrap items-center justify-between gap-2 text-sm'>
        {props.summary}
        {last > 0 && (
          <div className='flex items-center gap-2'>
            <Button
              type='button'
              size='sm'
              variant='outline'
              disabled={current === 0}
              onClick={() => setPage(current - 1)}
            >
              {t('Previous')}
            </Button>
            {current + 1}/{last + 1}
            <Button
              type='button'
              size='sm'
              variant='outline'
              disabled={current === last}
              onClick={() => setPage(current + 1)}
            >
              {t('Next')}
            </Button>
          </div>
        )}
      </div>
      <StaticDataTable
        data={props.rows.slice(current * pageSize, (current + 1) * pageSize)}
        getRowKey={(row) => row.id}
        emptyContent={props.empty ?? t('No Channels Found')}
        columns={[
          { id: 'id', header: 'ID', cell: (row) => `#${row.id}` },
          {
            id: 'name',
            header: t('Channel'),
            cell: (row) => (
              <div className='max-w-56'>
                <div className='truncate' title={row.name}>
                  {row.name}
                </div>
                <div
                  title={row.group}
                  className='text-muted-foreground truncate text-xs'
                >
                  {row.group}
                  {row.status !== 1 && ` · ${t('Disabled')}`}
                </div>
              </div>
            ),
          },
          {
            id: 'priority',
            header: t('Priority'),
            cell: (row) => row.priority,
          },
          {
            id: 'weight',
            header: t('Weight'),
            cell: (row) => formatNumber(row.weight),
          },
          ...(props.extra ?? []),
        ]}
      />
    </div>
  )
}

export function WeightPreview(props: {
  source: WeightSnapshot
  plan: WeightPlan
}) {
  const { t } = useTranslation()
  const changed = new Map(props.plan.changes.map((c) => [c.id, c.weight]))
  const rows = props.source.items.filter((c) => changed.has(c.id))
  const [selectedGroup, setGroup] = useState('')
  const [selectedModel, setModel] = useState('')
  const groups = [
    ...new Set(rows.filter((c) => c.routable).flatMap((c) => names(c.group))),
  ]
  const group = selectedGroup || groups[0] || ''
  const models = [
    ...new Set(
      rows
        .filter((c) => c.routable && names(c.group).includes(group))
        .flatMap((c) => names(c.models))
    ),
  ]
  const model = selectedModel || models[0] || ''
  const shares = props.source.memory_cache
    ? samePriorityShares(props.source.items, props.plan.changes, group, model)
    : new Map<number, { before: number; after: number }>()
  const extra: StaticDataTableColumn<WeightItem>[] = [
    {
      id: 'after',
      header: t('New weight'),
      cell: (c) => (
        <strong className='text-primary'>
          {formatNumber(changed.get(c.id))}
        </strong>
      ),
    },
  ]
  if (shares.size) {
    extra.push({
      id: 'share',
      header: t('Same-priority share'),
      cell: (c) => {
        const part = shares.get(c.id)
        if (!part) return '—'
        return (
          <span
            className={
              part.after >= 75 && part.after - part.before >= 20
                ? 'text-destructive font-medium'
                : undefined
            }
          >
            {formatPercent(part.before)} → {formatPercent(part.after)}
          </span>
        )
      },
    })
  }
  return (
    <div className='space-y-3'>
      {shares.size > 0 && (
        <>
          <div className='grid gap-2 sm:grid-cols-2'>
            <NativeSelect
              className='w-full min-w-0'
              aria-label={t('Group')}
              value={group}
              onChange={(e) => {
                setGroup(e.target.value)
                setModel('')
              }}
            >
              {groups.map((g) => (
                <NativeSelectOption key={g} value={g}>
                  {g}
                </NativeSelectOption>
              ))}
            </NativeSelect>
            <NativeSelect
              className='w-full min-w-0'
              aria-label={t('Model')}
              value={model}
              onChange={(e) => setModel(e.target.value)}
            >
              {models.map((m) => (
                <NativeSelectOption key={m} value={m}>
                  {m}
                </NativeSelectOption>
              ))}
            </NativeSelect>
          </div>
          <p className='text-muted-foreground text-xs'>
            {t(
              'Estimated shares include unchanged peers. Group and model only change the comparison. Actual traffic may vary.'
            )}
          </p>
        </>
      )}
      <WeightRows
        rows={rows}
        empty={t('No changes')}
        extra={extra}
        summary={
          <strong>
            {t('Channels to update')} · {formatNumber(rows.length)}
          </strong>
        }
      />
      {!!props.plan.skipped.length && (
        <p className='text-muted-foreground text-sm'>
          {t('Skipped')} · {props.plan.skipped.join(', ')}
        </p>
      )}
      <p className='text-sm'>
        {t(
          'Channels in recovery are excluded. Weights apply to every group and model on a channel.'
        )}
      </p>
    </div>
  )
}

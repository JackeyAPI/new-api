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
import { zodResolver } from '@hookform/resolvers/zod'
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { formatNumber } from '@/lib/format'

import {
  defaultFilters,
  filterWeights,
  operations,
  validWeight,
  weightSchema,
  type WeightForm,
  type WeightFilters,
  type WeightRequest,
  type WeightSnapshot,
} from '../../lib/channel-weights'
import { WeightScope, type Scope } from './filters'
import { WeightRows } from './rows'
import { useWeightLabels } from './use-weight-labels'

export interface Selection {
  checked: number[]
  selectionCount?: number
  page: number[]
  initial: Partial<WeightFilters>
}

export function WeightEditor(
  props: Selection & {
    source: WeightSnapshot
    busy: boolean
    onPreview: (req: WeightRequest) => void
    hidden: boolean
  }
) {
  const { t } = useTranslation()
  const labels = useWeightLabels()
  const intended = props.selectionCount ?? props.checked.length
  const [scope, setScope] = useState<Scope>(intended ? 'checked' : 'page')
  const [filters, setFilters] = useState<WeightFilters>({
    ...defaultFilters,
    ...props.initial,
  })
  const [includeZero, setZero] = useState(false)
  const [edits, setEdits] = useState<Record<number, string>>({})
  const {
    register,
    handleSubmit,
    watch,
    setValue,
    formState: { errors },
  } = useForm<WeightForm>({
    defaultValues: { operation: 'multiply', value: '' },
    resolver: zodResolver(weightSchema),
  })
  const operation = watch('operation')
  const visible = filterWeights(
    props.source.items,
    scope === 'all' ? null : props[scope],
    filters
  )
  const targets = visible.filter(
    (c) =>
      !c.protected &&
      (filters.status !== 'enabled' || c.routable) &&
      (c.weight > 0 || (includeZero && !c.owner_user_id))
  )
  const custom = operation === 'custom'
  const editsInScope = targets.filter(
    (c) => edits[c.id] !== undefined && edits[c.id] !== String(c.weight)
  )
  const invalid = custom && editsInScope.some((c) => !validWeight(edits[c.id]))
  const count = custom ? editsInScope.length : targets.length

  // Never reinterpret a stale selection as permission to edit the page.
  if (intended) {
    const ids = new Set(props.checked)
    const current = props.source.items.filter(
      (row) =>
        ids.has(row.id) &&
        (!props.initial.owner ||
          String(row.owner_user_id ?? 0) === props.initial.owner)
    )
    if (ids.size !== intended || current.length !== intended) {
      return (
        <p role='alert'>
          {t('Channel weights changed. Refresh and try again.')}
        </p>
      )
    }
  }

  function submit(fields: WeightForm) {
    if (props.busy || !count || invalid) return
    const body: WeightRequest = {
      revision: props.source.revision,
      operation: fields.operation,
      include_zero: includeZero,
      include_disabled: filters.status !== 'enabled',
    }
    if (fields.operation === 'custom') {
      body.custom = editsInScope.map((c) => ({
        id: c.id,
        weight: Number(edits[c.id]),
      }))
    } else {
      body.ids = targets.map((c) => c.id)
      body.value = fields.value
    }
    props.onPreview(body)
  }

  return (
    <form
      hidden={props.hidden}
      id='weight-editor'
      onSubmit={handleSubmit(submit)}
    >
      <fieldset disabled={props.busy} className='min-w-0 space-y-4'>
        <WeightScope
          {...{ scope, setScope, filters, includeZero, setZero }}
          ownerLocked={Boolean(props.initial.owner)}
          setFilters={(next) =>
            setFilters(
              props.initial.owner
                ? { ...next, owner: props.initial.owner }
                : next
            )
          }
          canSelect={Boolean(props.checked.length)}
        />
        <div className='flex flex-wrap gap-2'>
          <NativeSelect
            aria-label={t('Operation')}
            className='min-w-40 grow'
            {...register('operation', {
              onChange: () => setValue('value', ''),
            })}
          >
            {operations.map((op) => (
              <NativeSelectOption key={op} value={op}>
                {labels[op]}
              </NativeSelectOption>
            ))}
          </NativeSelect>
          {!custom && (
            <Input
              className='w-32 grow'
              aria-label={t('Value')}
              placeholder={t('Value')}
              inputMode='decimal'
              {...register('value')}
              aria-invalid={!!errors.value}
            />
          )}
          {['multiply', 'divide'].includes(operation) &&
            [2, 5, 10].map((n) => (
              <Button
                type='button'
                size='sm'
                key={n}
                variant='outline'
                onClick={() =>
                  setValue('value', String(n), { shouldValidate: true })
                }
              >
                {operation === 'multiply' ? '×' : '÷'}
                {n}
              </Button>
            ))}
        </div>
        <div className='flex flex-wrap items-center justify-between gap-2'>
          <span className='text-muted-foreground text-xs'>
            {t('Rounded to whole weights, minimum 1. Maximum 1,000,000.')}
          </span>
          <Button type='submit' disabled={props.busy || !count || invalid}>
            {t('Preview')} · {formatNumber(count)}
          </Button>
        </div>
        {(invalid || errors.value) && (
          <p role='alert' className='text-destructive text-sm'>
            {t(
              'Enter a positive value. Only factors and percentages accept up to four decimal places.'
            )}
          </p>
        )}
        <WeightRows
          rows={targets}
          summary={
            <span>
              {t('Channels')} · {formatNumber(targets.length)}　{t('Skipped')} ·{' '}
              {formatNumber(visible.length - targets.length)}
            </span>
          }
          extra={
            custom
              ? [
                  {
                    id: 'custom',
                    header: t('New weight'),
                    cell: (c) => (
                      <Input
                        className='w-28'
                        inputMode='numeric'
                        aria-label={`${t('New weight')} #${c.id}`}
                        value={edits[c.id] ?? String(c.weight)}
                        onChange={(e) =>
                          setEdits({ ...edits, [c.id]: e.target.value })
                        }
                        aria-invalid={
                          edits[c.id] !== undefined && !validWeight(edits[c.id])
                        }
                      />
                    ),
                  },
                ]
              : []
          }
        />
      </fieldset>
    </form>
  )
}

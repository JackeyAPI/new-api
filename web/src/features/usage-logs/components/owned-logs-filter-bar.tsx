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
import type { Table } from '@tanstack/react-table'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'

import { CompactDateTimeRangePicker } from './compact-date-time-range-picker'
import {
  LogsFilterField,
  LogsFilterInput,
  LogsFilterToolbar,
} from './logs-filter-toolbar'

export type ChannelOption = { id: number; name: string }
export type OwnedLogSearch = {
  startTime?: number
  endTime?: number
  model?: string
  upstreamRequestId?: string
}

export function OwnedLogsFilterBar<TData>(props: {
  table: Table<TData>
  channels: ChannelOption[]
  selectedChannel?: ChannelOption
  applied: OwnedLogSearch
  isFetching: boolean
  onChannelChange: (channel: string) => void
  onApply: (filters: OwnedLogSearch) => void
}) {
  const { t } = useTranslation()
  const [draft, setDraft] = useState(props.applied)
  const enableSearch = !!props.selectedChannel && !props.isFetching

  function search() {
    if (!enableSearch) return
    if (
      draft.startTime != null &&
      draft.endTime != null &&
      draft.startTime > draft.endTime
    ) {
      toast.error(t('End time must be after start time'))
      return
    }
    props.onApply({
      startTime: draft.startTime,
      endTime: draft.endTime,
      model: draft.model?.trim() || undefined,
      upstreamRequestId: draft.upstreamRequestId?.trim() || undefined,
    })
  }

  const channelFilter = (
    <LogsFilterField>
      <NativeSelect
        aria-label={t('Channel')}
        value={props.selectedChannel?.id ?? ''}
        disabled={props.channels.length === 0}
        onChange={(event) => props.onChannelChange(event.target.value)}
        className='w-full'
      >
        {!props.selectedChannel && (
          <NativeSelectOption value='' disabled>
            {t('Channel')}
          </NativeSelectOption>
        )}
        {props.channels.map((channel) => (
          <NativeSelectOption key={channel.id} value={channel.id}>
            {channel.name}
          </NativeSelectOption>
        ))}
      </NativeSelect>
    </LogsFilterField>
  )
  const dateFilter = (
    <LogsFilterField wide>
      <CompactDateTimeRangePicker
        start={draft.startTime != null ? new Date(draft.startTime) : undefined}
        end={draft.endTime != null ? new Date(draft.endTime) : undefined}
        onChange={({ start, end }) => {
          setDraft((state) => ({
            ...state,
            startTime: start?.getTime(),
            endTime: end?.getTime(),
          }))
        }}
      />
    </LogsFilterField>
  )
  const textFilters = (
    <>
      <LogsFilterField>
        <LogsFilterInput
          aria-label={t('Model Name')}
          placeholder={t('Model Name')}
          value={draft.model ?? ''}
          maxLength={512}
          onChange={(event) =>
            setDraft((state) => ({ ...state, model: event.target.value }))
          }
          onKeyDown={(event) => {
            if (event.key === 'Enter') search()
          }}
        />
      </LogsFilterField>
      <LogsFilterField>
        <LogsFilterInput
          aria-label={t('Upstream Request ID')}
          placeholder={t('Upstream Request ID')}
          value={draft.upstreamRequestId ?? ''}
          maxLength={128}
          onChange={(event) =>
            setDraft((state) => ({
              ...state,
              upstreamRequestId: event.target.value,
            }))
          }
          onKeyDown={(event) => {
            if (event.key === 'Enter') search()
          }}
        />
      </LogsFilterField>
    </>
  )

  return (
    <LogsFilterToolbar
      table={props.table}
      compactMobile
      primaryFilters={
        <>
          {channelFilter}
          {dateFilter}
          {textFilters}
        </>
      }
      mobilePinnedFilters={channelFilter}
      mobileFilters={
        <>
          {dateFilter}
          {textFilters}
        </>
      }
      mobileFilterCount={Object.values(draft).filter(Boolean).length}
      hasActiveFilters={
        !!props.selectedChannel && Object.values(draft).some(Boolean)
      }
      searchLoading={props.isFetching}
      searchDisabled={!props.selectedChannel}
      onReset={() => {
        setDraft({})
        props.onApply({})
      }}
      onSearch={search}
    />
  )
}

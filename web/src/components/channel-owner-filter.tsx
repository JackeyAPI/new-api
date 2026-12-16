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
import { useTranslation } from 'react-i18next'

import { Combobox } from '@/components/ui/combobox'
import { api } from '@/lib/api'
import { requireServerSuccess } from '@/lib/server-error-message'
import { cn } from '@/lib/utils'

interface ChannelOwnerFilterProps {
  value?: number
  onChange: (value: number | undefined) => void
  className?: string
  masked?: boolean
}

interface ChannelOwner {
  id: number
  username: string
}

export function ChannelOwnerFilter(props: ChannelOwnerFilterProps) {
  const { t } = useTranslation()
  const query = useQuery({
    queryKey: ['root-channel-owners'],
    queryFn: async () => {
      const response = await api.get<{
        success: boolean
        data: ChannelOwner[]
      }>('/api/channel/owners')
      const owners = requireServerSuccess(response.data).data
      if (!Array.isArray(owners)) {
        throw new Error(
          t('Channel supplier filter is unavailable. Refresh and try again.')
        )
      }
      return owners
    },
    staleTime: 30_000,
  })
  const options = [
    { value: 'all', label: t('All channel suppliers') },
    { value: '0', label: t('Platform / unassigned') },
    ...(query.data ?? []).map((owner) => ({
      value: String(owner.id),
      label: props.masked ? `#${owner.id}` : `#${owner.id} · ${owner.username}`,
    })),
  ]
  // A deep link can refer to an owner whose last channel was deleted.
  // Keep the filter visible instead of silently showing a global selection.
  const selected = props.value === undefined ? 'all' : String(props.value)
  if (!options.some((item) => item.value === selected)) {
    options.push({ value: selected, label: `#${selected}` })
  }

  return (
    <Combobox
      options={options}
      allowCustomValue={false}
      aria-label={t('Channel supplier')}
      placeholder={t('Channel supplier')}
      value={selected}
      onValueChange={(value) => {
        if (value) props.onChange(value === 'all' ? undefined : Number(value))
      }}
      className={cn('h-8 w-full min-w-0 text-sm sm:w-48', props.className)}
    />
  )
}

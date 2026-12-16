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
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'

import { defaultFilters, type WeightFilters } from '../../lib/channel-weights'

export type Scope = 'checked' | 'page' | 'all'
interface ScopeProps {
  scope: Scope
  setScope: (value: Scope) => void
  canSelect: boolean
  ownerLocked?: boolean
  filters: WeightFilters
  setFilters: (filters: WeightFilters) => void
  includeZero: boolean
  setZero: (value: boolean) => void
}

export function WeightScope(props: ScopeProps) {
  const { t } = useTranslation()
  const f = props.filters
  const set = (key: keyof WeightFilters, value: string) =>
    props.setFilters({ ...f, [key]: value })
  const fields: [keyof WeightFilters, string][] = [
    ['ids', t('Channel IDs')],
    ['group', t('Group')],
    ['model', t('Model')],
    ['tag', t('Tag')],
    ['owner', t('Owner ID')],
    ['priority', t('Priority')],
    ['min', t('Minimum weight')],
    ['max', t('Maximum weight')],
    ['type', t('Type ID')],
  ]
  return (
    <div className='space-y-3'>
      <div className='grid gap-2 sm:grid-cols-3'>
        <NativeSelect
          aria-label={t('Scope')}
          className='w-full'
          value={props.scope}
          onChange={(e) => props.setScope(e.target.value as Scope)}
        >
          <NativeSelectOption value='checked' disabled={!props.canSelect}>
            {t('Selected channels')}
          </NativeSelectOption>
          <NativeSelectOption value='page'>
            {t('Current page')}
          </NativeSelectOption>
          <NativeSelectOption value='all'>
            {t('All pages with these filters')}
          </NativeSelectOption>
        </NativeSelect>
        <NativeSelect
          aria-label={t('Status')}
          className='w-full'
          value={f.status}
          onChange={(e) => set('status', e.target.value)}
        >
          <NativeSelectOption value='enabled'>
            {t('Enabled')}
          </NativeSelectOption>
          <NativeSelectOption value='disabled'>
            {t('Disabled')}
          </NativeSelectOption>
          <NativeSelectOption value='2'>
            {t('Manually disabled')}
          </NativeSelectOption>
          <NativeSelectOption value='3'>
            {t('Automatically disabled')}
          </NativeSelectOption>
          <NativeSelectOption value='all'>
            {t('All statuses')}
          </NativeSelectOption>
        </NativeSelect>
        <Input
          aria-label={t('Channel name')}
          placeholder={t('Channel name')}
          value={f.name}
          onChange={(e) => set('name', e.target.value)}
        />
      </div>
      <details
        open={
          props.scope === 'all' ||
          Boolean(f.group || f.model || f.type || f.owner)
        }
        className='text-sm'
      >
        <summary className='cursor-pointer font-medium'>{t('Filters')}</summary>
        <div className='mt-2 grid grid-cols-2 gap-2 sm:grid-cols-3'>
          {fields.map(([key, title]) => (
            <Label key={key} className='flex-col items-start gap-1 text-xs'>
              {title}
              <Input
                placeholder={key === 'ids' ? '87,89,397-438' : undefined}
                disabled={key === 'owner' && props.ownerLocked}
                value={f[key]}
                onChange={(e) => set(key, e.target.value)}
              />
            </Label>
          ))}
        </div>
        <Button
          type='button'
          variant='link'
          size='sm'
          onClick={() => props.setFilters(defaultFilters)}
        >
          {t('Reset filters')}
        </Button>
      </details>
      <Label className='gap-2 text-xs'>
        <Checkbox
          checked={!props.includeZero}
          onCheckedChange={(value) => props.setZero(!value)}
        />
        {t('Keep zero weights unchanged')}
      </Label>
      <p className='text-muted-foreground text-xs'>
        {t(
          'Channels in recovery are excluded. Weights apply to every group and model on a channel.'
        )}
      </p>
    </div>
  )
}

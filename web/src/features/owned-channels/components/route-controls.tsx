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
import { useId } from 'react'
import { useTranslation } from 'react-i18next'

import { MultiSelect } from '@/components/multi-select'
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { PLATFORM_DISABLED_MESSAGE } from '../lib/supplier-route'
import type { SupplierGrant } from '../types'

type ControlProps = {
  grant: SupplierGrant
  max: number
  selected: string[]
  onGroups: (value: string[]) => void
  weight: number | undefined
  onWeight: (value: number) => void
  priority: number
  onPriority: (value: number) => void
  enabled: boolean
  platformDisabled?: boolean
  toggle: (enabled: boolean) => void
  errors?: { groups?: boolean; weight?: boolean; priority?: boolean }
  disabled: boolean
}

export function RouteControls(props: ControlProps) {
  const id = useId()
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  return (
    <FieldGroup className='gap-3'>
      <Field orientation='horizontal'>
        <FieldLabel htmlFor={`${id}-enable`}>{t('Enabled')}</FieldLabel>
        <Switch
          id={`${id}-enable`}
          checked={props.enabled && !props.platformDisabled}
          aria-describedby={`${id}-enable-hint`}
          onCheckedChange={props.toggle}
          disabled={props.disabled || props.platformDisabled}
        />
      </Field>
      <FieldDescription id={`${id}-enable-hint`}>
        {props.platformDisabled
          ? t(PLATFORM_DISABLED_MESSAGE)
          : t(
              'Enabling starts routing without a connection test. To test first, save the channel disabled.'
            )}
      </FieldDescription>
      <Field>
        <FieldLabel htmlFor={`${id}-priority`}>{t('Priority')}</FieldLabel>
        <Input
          type='number'
          id={`${id}-priority`}
          value={Number.isNaN(props.priority) ? '' : props.priority}
          min={0}
          max={1}
          step={1}
          onChange={(event) => props.onPriority(event.target.valueAsNumber)}
          aria-invalid={!!props.errors?.priority}
          disabled={props.disabled}
        />
        {props.errors?.priority && (
          <FieldError>{t('Priority must be 0 or 1.')}</FieldError>
        )}
      </Field>
      <Field>
        <FieldLabel htmlFor={`${id}-groups`}>
          {t('Authorized groups')}
        </FieldLabel>
        <MultiSelect
          id={`${id}-groups`}
          options={props.grant.groups.map((value) => ({ label: value, value }))}
          selected={props.selected}
          onChange={props.onGroups}
          disabled={props.disabled}
          placeholder={t('Authorized groups')}
        />
        {props.errors?.groups && (
          <FieldError>
            {t('Choose authorized groups within 64 bytes.')}
          </FieldError>
        )}
      </Field>
      <Field>
        <FieldLabel htmlFor={`${id}-target`}>{t('Target weight')}</FieldLabel>
        <Input
          type='number'
          min={1}
          max={props.max}
          step={1}
          id={`${id}-target`}
          value={props.weight || ''}
          onChange={(event) => props.onWeight(Number(event.target.value))}
          disabled={props.disabled}
          aria-invalid={!!props.errors?.weight}
          placeholder={`1–${props.max}`}
        />
        <FieldDescription>
          {t('Maximum channel weight')} · {formatNumber(props.max, locale)}
        </FieldDescription>
        {props.errors?.weight && (
          <FieldError>
            {t('Channel weight is outside the allowed range.')}
          </FieldError>
        )}
      </Field>

      <FieldDescription className='break-all'>
        {t('Allowed upstream hosts')} ·{' '}
        {props.grant.hosts.length > 0
          ? props.grant.hosts.join(', ')
          : t('All public hosts that pass security checks')}
      </FieldDescription>
    </FieldGroup>
  )
}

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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useId } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { z } from 'zod'

import { Dialog } from '@/components/dialog'
import { Button } from '@/components/ui/button'
import {
  Field,
  FieldDescription,
  FieldError,
  FieldLabel,
} from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Textarea } from '@/components/ui/textarea'
import { CHANNEL_TYPES } from '@/features/channels/constants'
import { handleServerError } from '@/lib/handle-server-error'

import { createOwnedChannel, saveOwnedChannel } from '../api'
import type { OwnedChannel } from '../types'

const createSchema = z.object({
  name: z.string().trim().min(1),
  keys: z.string().trim(),
  base_url: z.string().trim().url().startsWith('https://'),
  remark: z.string(),
  models: z.string(),
  type: z.number(),
})

type CreateChannelDialogProps = {
  channel?: OwnedChannel
  onClose: () => void
}

export function CreateChannelDialog(props: CreateChannelDialogProps) {
  const { t } = useTranslation()
  const formId = useId()
  const queryClient = useQueryClient()
  const form = useForm<z.infer<typeof createSchema>>({
    resolver: zodResolver(createSchema),
    defaultValues: {
      name: props.channel?.name ?? '',
      keys: '',
      type: props.channel?.type ?? 1,
      base_url: props.channel?.base_url ?? '',
      models: props.channel?.models ?? '',
      remark: props.channel?.remark ?? '',
    },
  })
  const create = useMutation({
    mutationFn: (values: z.infer<typeof createSchema>) => {
      const payload = { ...values, keys: values.keys || undefined }
      return props.channel
        ? saveOwnedChannel(props.channel.id, payload)
        : createOwnedChannel(payload)
    },
    gcTime: 0,
    meta: { errorToast: false },
    onError: (error) => handleServerError(error),
    onSuccess: () => {
      toast.success(
        t(props.channel ? 'Saved successfully' : 'Channel created successfully')
      )
      void queryClient.invalidateQueries({ queryKey: ['owned-channels'] })
      props.onClose()
    },
    onSettled: () => {
      form.resetField('keys')
      create.reset()
    },
  })

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !create.isPending) props.onClose()
      }}
      title={t(props.channel ? 'Edit Channel' : 'Create Channel')}
      description={t(
        'An enabled channel receives traffic only after the platform assigns a routing group and sets a weight greater than zero.'
      )}
      footer={
        <>
          <Button
            variant='outline'
            onClick={props.onClose}
            disabled={create.isPending}
          >
            {t('Cancel')}
          </Button>
          <Button type='submit' form={formId} disabled={create.isPending}>
            {t(props.channel ? 'Save' : 'Create')}
          </Button>
        </>
      }
    >
      <form
        id={formId}
        className='space-y-4'
        onSubmit={form.handleSubmit((values) => {
          const destinationChanged =
            props.channel &&
            (props.channel.type !== values.type ||
              !URL.canParse(props.channel.base_url) ||
              new URL(props.channel.base_url).origin !==
                new URL(values.base_url).origin)
          if ((!props.channel || destinationChanged) && !values.keys) {
            form.setError('keys', { message: t('API key is required') })
            return
          }
          create.mutate(values)
        })}
      >
        <Field data-invalid={Boolean(form.formState.errors.name)}>
          <FieldLabel htmlFor={`${formId}-name`}>{t('Name')}</FieldLabel>
          <Input
            id={`${formId}-name`}
            {...form.register('name')}
            aria-invalid={Boolean(form.formState.errors.name)}
            disabled={create.isPending}
            maxLength={100}
            required
          />
          {form.formState.errors.name && (
            <FieldError>{t('Enter a name')}</FieldError>
          )}
        </Field>
        <Field>
          <FieldLabel htmlFor={`${formId}-type`}>
            {t('Channel Type')}
          </FieldLabel>
          <NativeSelect
            id={`${formId}-type`}
            {...form.register('type', { valueAsNumber: true })}
          >
            {([1, 14, 24, 43, 59, 60] as const).map((type) => (
              <NativeSelectOption key={type} value={type}>
                {CHANNEL_TYPES[type]}
              </NativeSelectOption>
            ))}
          </NativeSelect>
        </Field>
        <Field>
          <FieldLabel htmlFor={`${formId}-url`}>{t('Base URL')}</FieldLabel>
          <Input
            id={`${formId}-url`}
            {...form.register('base_url')}
            type='url'
            autoComplete='off'
            required
          />
          {form.formState.errors.base_url && (
            <FieldError>{t('Invalid base URL')}</FieldError>
          )}
        </Field>
        <Field>
          <FieldLabel htmlFor={`${formId}-models`}>{t('Models')}</FieldLabel>
          <Input
            id={`${formId}-models`}
            {...form.register('models')}
            placeholder={t(
              'Comma-separated model names, e.g., gpt-4,gpt-3.5-turbo'
            )}
          />
        </Field>
        <Field>
          <FieldLabel htmlFor={`${formId}-remark`}>{t('Remark')}</FieldLabel>
          <Textarea id={`${formId}-remark`} {...form.register('remark')} />
        </Field>
        <Field data-invalid={Boolean(form.formState.errors.keys)}>
          <FieldLabel htmlFor={`${formId}-keys`}>{t('API Key')}</FieldLabel>
          <Textarea
            id={`${formId}-keys`}
            {...form.register('keys')}
            autoComplete='off'
            autoCapitalize='off'
            spellCheck={false}
            aria-invalid={Boolean(form.formState.errors.keys)}
            aria-describedby={`${formId}-key-hint`}
            disabled={create.isPending}
            required={!props.channel}
          />
          <FieldDescription id={`${formId}-key-hint`}>
            {t('One API key per line')}
          </FieldDescription>
          {form.formState.errors.keys && (
            <FieldError>{t('API key is required')}</FieldError>
          )}
        </Field>
      </form>
    </Dialog>
  )
}

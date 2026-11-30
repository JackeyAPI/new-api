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
import { Textarea } from '@/components/ui/textarea'
import { handleServerError } from '@/lib/handle-server-error'

import { createOwnedChannel } from '../api'

const createSchema = z.object({
  name: z.string().trim().min(1),
  keys: z.string().trim().min(1),
})

type CreateChannelDialogProps = {
  onClose: () => void
}

export function CreateChannelDialog(props: CreateChannelDialogProps) {
  const { t } = useTranslation()
  const formId = useId()
  const queryClient = useQueryClient()
  const form = useForm<z.infer<typeof createSchema>>({
    resolver: zodResolver(createSchema),
    defaultValues: { name: '', keys: '' },
  })
  const create = useMutation({
    mutationFn: createOwnedChannel,
    gcTime: 0,
    meta: { errorToast: false },
    onError: (error) => handleServerError(error),
    onSuccess: () => {
      toast.success(t('Channel created successfully'))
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
      title={t('Create Channel')}
      description={t(
        'A platform administrator will configure and enable this channel.'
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
            {t('Create')}
          </Button>
        </>
      }
    >
      <form
        id={formId}
        className='space-y-4'
        onSubmit={form.handleSubmit((values) => create.mutate(values))}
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
            required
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

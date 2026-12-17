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
import { useMutation, useQuery } from '@tanstack/react-query'
import { useId } from 'react'
import { Controller, useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import type { z } from 'zod'

import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { MultiSelect } from '@/components/multi-select'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Field,
  FieldGroup,
  FieldLabel,
  FieldError,
  FieldDescription,
} from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import {
  parseHosts,
  supplierGrantForm,
} from '@/features/owned-channels/lib/supplier-route'
import type { SupplierGrant } from '@/features/owned-channels/types'
import { handleServerError } from '@/lib/handle-server-error'
import {
  getServerErrorStatus,
  requireServerSuccess,
} from '@/lib/server-error-message'

import { readSupplierGrant, getGroups, updateSupplierGrant } from '../../api'
import type { User } from '../../types'
import { useUsers } from '../users-provider'

type Props = { owner: Pick<User, 'id' | 'username'>; close: () => void }
export function SupplierGrantDialog(props: Props) {
  const { t } = useTranslation()
  const { verificationActive, requestVerification } = useUsers()
  const lookup = useQuery({
    queryKey: ['supplier-grant', props.owner.id],
    queryFn: ({ signal }) => readSupplierGrant(props.owner.id, signal),
    gcTime: 0,
    refetchOnWindowFocus: false,
    retry: false,
  })
  const groups = useQuery({
    queryKey: ['groups'],
    queryFn: async () => requireServerSuccess(await getGroups()),
  })
  // Bind the proof to exactly the displayed snapshot. Never persist or replay it.
  const save = useMutation({
    retry: false,
    gcTime: 0,
    mutationFn: async (grant: SupplierGrant) => {
      const proof = await requestVerification({
        scope: 'admin.supplier_grant.update',
        context: grant,
        title: t('Verify supplier permissions'),
        description: t(
          'Confirm changes to {{username}} and their existing API write tokens.',
          { username: props.owner.username }
        ),
      })
      if (!proof) return false
      await updateSupplierGrant(grant, proof.proof_token)
      return true
    },
    onSuccess: (changed) => {
      if (!changed) return
      toast.success(t('Saved successfully'))
      props.close()
    },
    onError: (error) => handleServerError(error),
  })
  const conflict = getServerErrorStatus(save.error) === 409
  async function reload() {
    const snapshot = await lookup.refetch()
    if (snapshot.isSuccess) save.reset()
  }
  if (lookup.isSuccess && groups.isSuccess) {
    return (
      <GrantEditor
        key={lookup.data.revision}
        owner={props.owner}
        grant={lookup.data}
        groups={groups.data.data ?? []}
        close={props.close}
        busy={save.isPending || (conflict && lookup.isFetching)}
        reload={conflict ? reload : undefined}
        save={save.mutate}
        verificationActive={verificationActive}
      />
    )
  }
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) props.close()
      }}
      title={t('Supplier permissions')}
      description={`#${props.owner.id} · ${props.owner.username}`}
    >
      {lookup.isError || groups.isError ? (
        <ErrorState
          onRetry={() => {
            void reload()
            void groups.refetch()
          }}
        />
      ) : (
        <LoadingState />
      )}
    </Dialog>
  )
}

function GrantEditor(
  props: Props & {
    verificationActive: boolean
    grant: SupplierGrant
    groups: string[]
    busy: boolean
    reload?: () => void
    save: (value: SupplierGrant) => void
  }
) {
  const { t } = useTranslation()
  const id = useId()
  const grant = props.grant
  const form = useForm<z.infer<typeof supplierGrantForm>>({
    resolver: zodResolver(supplierGrantForm),
    defaultValues: {
      enabled: grant.enabled,
      hosts: grant.hosts.join('\n'),
      groups: grant.groups ?? [],
      cap: String(grant.max_weight || ''),
    },
  })
  const enabled = form.watch('enabled')
  const errors = form.formState.errors
  const submit = form.handleSubmit((data) => {
    if (props.reload || props.busy) return
    props.save({
      revision: grant.revision,
      owner_user_id: grant.owner_user_id,
      enabled: data.enabled,
      max_weight: data.enabled ? Number(data.cap) : 0,
      groups: data.enabled ? data.groups : [],
      hosts: data.enabled ? parseHosts(data.hosts) : [],
    })
  })
  return (
    <Dialog
      open={!props.verificationActive}
      onOpenChange={(open) => {
        if (!open && !props.busy) props.close()
      }}
      title={t('Supplier permissions')}
      description={`#${props.owner.id} · ${props.owner.username}`}
      contentClassName='sm:max-w-lg'
      showCloseButton={!props.busy}
    >
      <form noValidate onSubmit={submit}>
        <FieldGroup className='gap-4'>
          {props.reload && (
            <Alert className='gap-2'>
              <AlertDescription>
                {t('Settings changed. Refresh and try again.')}
              </AlertDescription>
              <Button
                type='button'
                variant='outline'
                size='sm'
                className='justify-self-start'
                disabled={props.busy}
                onClick={props.reload}
              >
                {t('Reload')}
              </Button>
            </Alert>
          )}
          <Field orientation='horizontal'>
            <FieldLabel htmlFor={`${id}-enabled`}>
              {t('Allow self-service launch and weight changes')}
            </FieldLabel>
            <Controller
              control={form.control}
              name='enabled'
              render={({ field }) => (
                <Switch
                  id={`${id}-enabled`}
                  checked={field.value}
                  onCheckedChange={field.onChange}
                  disabled={props.busy}
                />
              )}
            />
          </Field>
          <FieldDescription>
            {t(
              'This also applies to existing API write tokens. Existing traffic and weights are unchanged.'
            )}
          </FieldDescription>
          {enabled && (
            <>
              <Field>
                <FieldLabel htmlFor={`${id}-groups`}>
                  {t('Authorized groups')}
                </FieldLabel>
                <Controller
                  control={form.control}
                  name='groups'
                  render={({ field }) => (
                    <MultiSelect
                      id={`${id}-groups`}
                      options={props.groups
                        .filter((value) => value !== 'auto')
                        .map((value) => ({ label: value, value }))}
                      selected={field.value}
                      onChange={field.onChange}
                      disabled={props.busy}
                      placeholder={t('Authorized groups')}
                    />
                  )}
                />
                {errors.groups?.message && (
                  <FieldError>{t(errors.groups.message)}</FieldError>
                )}
              </Field>
              <Field>
                <FieldLabel htmlFor={`${id}-hosts`}>
                  {t('Allowed upstream hosts')}
                </FieldLabel>
                <Textarea
                  id={`${id}-hosts`}
                  rows={3}
                  placeholder='api.example.com'
                  autoComplete='off'
                  spellCheck={false}
                  disabled={props.busy}
                  aria-invalid={!!errors.hosts}
                  aria-describedby={`${id}-hosts-hint`}
                  {...form.register('hosts')}
                />
                <FieldDescription id={`${id}-hosts-hint`}>
                  {t(
                    'Leave blank to allow all public hosts that pass security checks. To restrict access, enter one host per line with an optional port.'
                  )}
                </FieldDescription>
                {errors.hosts?.message && (
                  <FieldError>{t(errors.hosts.message)}</FieldError>
                )}
              </Field>
              <Field>
                <FieldLabel htmlFor={`${id}-cap`}>
                  {t('Maximum channel weight')}
                </FieldLabel>
                <Input
                  id={`${id}-cap`}
                  type='number'
                  min={1}
                  max={1000}
                  step={1}
                  disabled={props.busy}
                  placeholder='1–1000'
                  aria-invalid={!!errors.cap}
                  {...form.register('cap')}
                />
                {errors.cap?.message && (
                  <FieldError>{t(errors.cap.message)}</FieldError>
                )}
                <FieldDescription>
                  {t(
                    'Suppliers may choose priority 0 or 1. The default is 1. A rise of 10 percentage points in 5 minutes triggers a warning only.'
                  )}
                </FieldDescription>
              </Field>
            </>
          )}
          <div className='flex justify-end gap-2'>
            <Button
              type='button'
              variant='outline'
              disabled={props.busy}
              onClick={props.close}
            >
              {t('Cancel')}
            </Button>
            <Button
              type='submit'
              disabled={props.busy || !!props.reload || !form.formState.isDirty}
            >
              {t('Save permissions')}
            </Button>
          </div>
        </FieldGroup>
      </form>
    </Dialog>
  )
}

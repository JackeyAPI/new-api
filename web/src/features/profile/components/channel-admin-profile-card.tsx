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
import { UserRound } from 'lucide-react'
import { useEffect, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Button } from '@/components/ui/button'
import { Field, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { TitledCard } from '@/components/ui/titled-card'
import { EmailBindDialog } from '@/features/security/components/dialogs/email-bind-dialog'
import { handleServerError } from '@/lib/handle-server-error'
import { requireServerSuccess } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import { updateUserProfile } from '../api'
import type { UserProfile } from '../types'

export function ChannelAdminProfileCard({
  profile,
  onUpdate,
}: {
  profile: UserProfile
  onUpdate: () => void
}) {
  const { t } = useTranslation()
  const nameId = useId()
  const [name, setName] = useState(profile.display_name)
  const [saving, setSaving] = useState(false)
  const [emailOpen, setEmailOpen] = useState(false)
  useEffect(() => setName(profile.display_name), [profile.display_name])

  async function saveName() {
    setSaving(true)
    try {
      const displayName = name.trim()
      requireServerSuccess(
        await updateUserProfile({ display_name: displayName })
      )
      const current = useAuthStore.getState().auth
      if (current.user?.id === profile.id) {
        current.setUser({ ...current.user, display_name: displayName })
      }
      onUpdate()
      toast.success(t('Update successful'))
    } catch (error) {
      handleServerError(error, t('Failed to update settings'))
    } finally {
      setSaving(false)
    }
  }

  return (
    <TitledCard
      title={t('Profile')}
      icon={<UserRound />}
      iconTone='info'
      disableHoverEffect
    >
      <div className='space-y-4'>
        <form
          className='flex items-end gap-3'
          onSubmit={(event) => {
            event.preventDefault()
            if (name.trim() && !saving) void saveName()
          }}
        >
          <Field className='grow'>
            <FieldLabel htmlFor={nameId}>{t('Display Name')}</FieldLabel>
            <Input
              id={nameId}
              value={name}
              onChange={(event) => setName(event.target.value)}
              maxLength={20}
              required
            />
          </Field>
          <Button
            type='submit'
            disabled={
              saving || !name.trim() || name.trim() === profile.display_name
            }
          >
            {t('Save Changes')}
          </Button>
        </form>
        <div className='flex flex-wrap items-center justify-between gap-3 border-t pt-4'>
          <div className='min-w-0'>
            <p className='text-sm font-medium'>{t('Email Address')}</p>
            <p className='text-muted-foreground text-sm break-all'>
              {profile.email || t('Not bound')}
            </p>
          </div>
          <Button
            type='button'
            variant='outline'
            onClick={() => setEmailOpen(true)}
          >
            {profile.email ? t('Change email') : t('Bind Email')}
          </Button>
        </div>
      </div>
      <EmailBindDialog
        open={emailOpen}
        onOpenChange={setEmailOpen}
        currentEmail={profile.email}
        onSuccess={onUpdate}
      />
    </TitledCard>
  )
}

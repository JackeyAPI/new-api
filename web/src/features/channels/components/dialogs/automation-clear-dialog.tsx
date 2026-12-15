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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  SecureVerificationDialog,
  useSecureVerification,
} from '@/features/auth/secure-verification'
import { api } from '@/lib/api'
import { handleServerError } from '@/lib/handle-server-error'
import { requireServerSuccess } from '@/lib/server-error-message'

import { channelsQueryKeys } from '../../lib'

export function AutomationClearDialog(props: {
  channelId: number
  operationId: string
  close: () => void
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const verification = useSecureVerification()
  const action = useMutation({
    retry: false,
    gcTime: 0,
    mutationFn: async () => {
      const proof = await verification.requestVerification({
        scope: 'admin.channel_automation.clear',
        context: {
          channel_id: props.channelId,
          operation_id: props.operationId,
        },
        title: t('Clear automation hold'),
        description: t(
          'Channel #{{id}} will keep its current weight and status.',
          { id: props.channelId }
        ),
      })
      if (!proof) return false
      const result = await api.post(
        `/api/channel/sku-5648/automation-clear/${props.channelId}`,
        { operation_id: props.operationId },
        {
          singleUseAuthorization: true,
          headers: { 'X-Security-Proof': proof.proof_token },
        }
      )
      requireServerSuccess(result.data)
      return true
    },
    onError: (error) => handleServerError(error),
    onSuccess: (cleared) => {
      if (!cleared) return
      void client.invalidateQueries({ queryKey: channelsQueryKeys.lists() })
      toast.success(t('Saved successfully'))
      props.close()
    },
  })
  return (
    <>
      <ConfirmDialog
        open={!verification.isActive}
        onOpenChange={(open) => {
          if (!open && !action.isPending) props.close()
        }}
        title={t('Clear automation hold')}
        desc={t('Channel #{{id}} will keep its current weight and status.', {
          id: props.channelId,
        })}
        handleConfirm={() => action.mutate()}
        isLoading={action.isPending}
        destructive
      />
      <SecureVerificationDialog {...verification.dialogProps} />
    </>
  )
}

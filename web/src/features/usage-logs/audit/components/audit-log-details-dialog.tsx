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
import type { TFunction } from 'i18next'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { getAccessTokenScopes } from '@/features/security/api'
import dayjs from '@/lib/dayjs'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import {
  DetailRow,
  DetailSection,
} from '../../components/dialogs/log-detail-layout'
import type { AuditLog } from '../api'
import {
  auditFieldLabel,
  buildAuditDetails,
  isAuditDetailObject,
} from '../lib/audit-details'
import { AuditDetailFields } from './audit-detail-fields'
import { AuditDetailValue } from './audit-detail-value'

function channelAuditStatus(value: unknown, t: TFunction) {
  if (value === 1) return t('Enabled')
  if (value === 2) return t('Disabled')
  if (value === 3) return t('Auto Disabled')
  return typeof value === 'number' ? String(value) : t('Not recorded')
}

function ChannelSnapshotValue(props: { field: string; value: unknown }) {
  const { t } = useTranslation()
  const { field, value } = props
  if (value === undefined) return t('Not recorded')
  if (value === null || value === '') return t('None')
  if (field === 'keys' && Array.isArray(value)) {
    if (!value.length) return t('None')
    const hints = value.map((key) =>
      isAuditDetailObject(key) && typeof key.hint === 'string'
        ? `${key.hint} (${channelAuditStatus(key.status, t)})`
        : t('Not recorded')
    )
    return <span className='whitespace-pre-line'>{hints.join('\n')}</span>
  }
  if (field === 'status') return channelAuditStatus(value, t)
  if (typeof value === 'boolean') return value ? t('Yes') : t('No')
  if (typeof value === 'string' || typeof value === 'number') {
    return String(value)
  }
  return t('Not recorded')
}

export function AuditLogDetailsDialog(props: { entry: AuditLog }) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const isRoot = useAuthStore(
    (state) => state.auth.user?.role === ROLE.SUPER_ADMIN
  )
  const scopes = useQuery({
    queryKey: ['access-token-scopes'],
    queryFn: getAccessTokenScopes,
    enabled:
      open &&
      (props.entry.action === 'access_token.generate' ||
        props.entry.action === 'access_token.update'),
    staleTime: Infinity,
  })
  const detail = buildAuditDetails(props.entry, t, {
    hideRootInfo: !isRoot,
    scopeResources: scopes.data?.resources,
  })
  const identifiers = [
    { label: t('Route'), value: props.entry.route },
    { label: t('Request ID'), value: props.entry.request_id },
    { label: t('Token identifier'), value: props.entry.token_ref },
  ].filter((field) => !!field.value)
  const hasOperation =
    detail.actor ||
    detail.target ||
    detail.authentication ||
    detail.fields.length ||
    detail.metadataUnavailable
  const hasRequest = Boolean(
    props.entry.method ||
    props.entry.status ||
    props.entry.ip ||
    props.entry.user_agent ||
    identifiers.length
  )
  return (
    <Dialog
      open={open}
      onOpenChange={setOpen}
      title={t('Log Details')}
      description={t('View the complete details for this log entry')}
      descriptionClassName='sr-only'
      trigger={
        <Button variant='ghost' size='sm' className='h-7 px-2'>
          {t('Details')}
        </Button>
      }
      contentClassName='min-w-0 sm:max-w-lg max-sm:max-h-(--dialog-available-height) max-sm:w-[calc(100vw-1.5rem)] max-sm:max-w-[calc(100vw-1.5rem)]'
      titleClassName='text-base'
      contentHeight='auto'
      bodyClassName='space-y-3'
    >
      <div className='min-w-0 space-y-1.5'>
        <p className='text-sm leading-relaxed font-medium break-words'>
          {detail.summary}
        </p>
        {detail.operation?.description && (
          <p className='text-muted-foreground text-sm leading-relaxed break-words'>
            {detail.operation.description}
          </p>
        )}
        <div className='flex flex-wrap items-center gap-2 text-xs'>
          <StatusBadge
            label={props.entry.success ? t('Success') : t('Failed')}
            variant={props.entry.success ? 'success' : 'danger'}
            copyable={false}
          />
          {Number.isFinite(props.entry.created_at) && (
            <span className='text-muted-foreground tabular-nums'>
              {dayjs.unix(props.entry.created_at).format('YYYY-MM-DD HH:mm:ss')}
            </span>
          )}
        </div>
      </div>
      {detail.operation && (
        <DetailSection
          label={
            detail.quotaOperation
              ? t('Quota adjustment details')
              : t('Token operation details')
          }
        >
          <AuditDetailFields fields={detail.operation.fields} />
        </DetailSection>
      )}
      {detail.channelSnapshot.keys.length > 0 && (
        <DetailSection label={t('Channel configuration')}>
          <Table
            aria-label={t('Channel configuration')}
            className='table-fixed text-xs'
          >
            <TableHeader>
              <TableRow>
                <TableHead>{t('Field')}</TableHead>
                <TableHead>{t('Previous value')}</TableHead>
                <TableHead>{t('New value')}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody className='[&>tr]:h-auto'>
              {detail.channelSnapshot.keys.map((field) => (
                <TableRow key={field}>
                  <TableHead
                    scope='row'
                    className='h-auto py-2 whitespace-normal'
                  >
                    {auditFieldLabel(field, t)}
                  </TableHead>
                  <TableCell className='break-all whitespace-normal'>
                    <ChannelSnapshotValue
                      field={field}
                      value={detail.channelSnapshot.before[field]}
                    />
                  </TableCell>
                  <TableCell className='break-all whitespace-normal'>
                    <ChannelSnapshotValue
                      field={field}
                      value={detail.channelSnapshot.after[field]}
                    />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </DetailSection>
      )}
      {hasOperation && (
        <DetailSection label={t('Operation Audit Info')}>
          {detail.actor && (
            <DetailRow label={t('Operator')} value={detail.actor} />
          )}
          {detail.actorRole && (
            <DetailRow label={t('Role')} value={detail.actorRole} />
          )}
          {!detail.operation && detail.target && (
            <DetailRow label={t('Target')} value={detail.target} />
          )}
          {detail.authentication && (
            <DetailRow
              label={t('Authentication Method')}
              value={detail.authentication}
            />
          )}
          {!detail.operation && <AuditDetailFields fields={detail.fields} />}
          {detail.metadataUnavailable && (
            <p className='text-muted-foreground text-xs'>
              {t('Audit metadata is unavailable')}
            </p>
          )}
        </DetailSection>
      )}
      {hasRequest && (
        <DetailSection label={t('Request')}>
          {props.entry.method && (
            <DetailRow label={t('Method')} value={props.entry.method} mono />
          )}
          {!!props.entry.status && (
            <DetailRow label='HTTP' value={props.entry.status} mono />
          )}
          {props.entry.ip && (
            <DetailRow label='IP' value={props.entry.ip} mono />
          )}
          {props.entry.user_agent && (
            <DetailRow
              label={t('Client')}
              value={
                <AuditDetailValue
                  label={t('User Agent')}
                  value={props.entry.user_agent}
                  mono
                  copyable
                />
              }
            />
          )}
          {identifiers.map((field) => (
            <DetailRow
              key={field.label}
              label={field.label}
              value={
                <AuditDetailValue
                  label={field.label}
                  value={field.value}
                  mono
                  copyable
                />
              }
            />
          ))}
        </DetailSection>
      )}
      {!!Object.keys(detail.extra).length && (
        <DetailSection label={t('Additional information')}>
          <AuditDetailFields
            fields={Object.entries(detail.extra).map(([key, value]) => ({
              label: auditFieldLabel(key, t),
              value,
            }))}
          />
        </DetailSection>
      )}
    </Dialog>
  )
}

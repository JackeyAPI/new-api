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
import type { AxiosResponse } from 'axios'
import { t } from 'i18next'

export class ChannelOwnerFilterError extends Error {}

// During a rolling deployment an older server can return a successful,
// unfiltered response. Only consume data if it confirms the requested scope.
export function requireOwnerFilter(
  owner: string | number | undefined | null,
  headers: AxiosResponse['headers'] | Headers,
  body?: ReadableStream<Uint8Array>
) {
  if (owner === null || owner === undefined) return
  const name = 'x-channel-owner-id'
  const actual =
    typeof headers?.get === 'function'
      ? headers.get(name)
      : Object.entries(headers ?? {}).find(
          ([key]) => key.toLowerCase() === name
        )?.[1]
  if (actual !== String(owner)) {
    void body?.cancel().catch(() => undefined)
    throw new ChannelOwnerFilterError(
      t('Channel supplier filter is unavailable. Refresh and try again.')
    )
  }
}

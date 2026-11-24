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
import type { SystemStatus } from '@/features/auth/types'
import type { ApiInfoItem } from '@/features/dashboard/types'

function isApiAddress(value: unknown, origin: string): value is string {
  if (typeof value !== 'string' || !/^https?:\/\//i.test(value.trim())) {
    return false
  }
  try {
    const url = new URL(value)
    return (
      !url.username &&
      !url.password &&
      !url.search &&
      !url.hash &&
      (url.protocol === 'https:' || !origin.startsWith('https:'))
    )
  } catch {
    return false
  }
}

export function getPublicApiInfo(
  status: SystemStatus | null,
  deploymentAddress: string | undefined,
  origin: string
) {
  const configured = status?.api_info ?? status?.data?.api_info
  const enabled = status?.api_info_enabled ?? status?.data?.api_info_enabled
  const items: ApiInfoItem[] =
    enabled !== false && Array.isArray(configured)
      ? configured.filter((item) => isApiAddress(item?.url, origin))
      : []
  const fallbackAddress = [
    deploymentAddress,
    status?.server_address,
    status?.serverAddress,
    status?.data?.server_address,
    status?.data?.serverAddress,
  ].find((address): address is string => isApiAddress(address, origin))
  const address = (items[0]?.url || fallbackAddress || origin).trim()
  // Exports append their own OpenAI, Anthropic or Gemini protocol paths.
  const baseUrl = address
    .replace(/\/+$/, '')
    .replace(/\/v1(?:\/chat\/completions)?$/, '')

  return { items, fallbackAddress: fallbackAddress?.trim(), baseUrl }
}

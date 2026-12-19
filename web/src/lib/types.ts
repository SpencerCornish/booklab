export type BookingStatus = 'confirmed' | 'cancelled' | 'completed' | 'charging' | 'charged'

export interface NewCustomerRestriction {
  start_date: string
  end_date: string
  message: string
}

export interface NewUserGate {
  enabled: boolean
  question: string
}

export interface NewUserWindow {
  weekday: number // 0 = Sunday … 6 = Saturday
  start: string // HH:MM
  end: string // HH:MM
}

export interface NewUserGateAdmin extends NewUserGate {
  schedule: NewUserWindow[]
}

export interface PublicSettings {
  resource_name: string
  hourly_rate_cents: number
  currency: string
  bookable_start: string
  bookable_end: string
  min_hours: number
  max_hours: number
  min_lead_hours: number
  timezone: string
  referral_sources: string[]
  new_customer_restriction?: NewCustomerRestriction | null
  new_user_gate?: NewUserGate | null
}

export interface SecretLinkSettings {
  enabled: boolean
  allow_outside_hours: boolean
  // Read-only: issued by the enable-time bootstrap / rotate endpoint. The
  // settings PUT must not send them back (the server's JSON decoder is strict).
  token?: string | null
  url?: string | null
}

/** GET /api/secret-link/verify — valid is false for disabled/mismatched tokens. */
export interface SecretLinkVerifyResponse {
  valid: boolean
  resource_name?: string
  any_hours?: boolean
}

export interface Settings extends PublicSettings {
  reminder_hours_before: number
  notification_emails: string
  auto_charge_delay_minutes: number
  terms_content: string
  privacy_content: string
  new_user_gate: NewUserGateAdmin | null
  secret_link: SecretLinkSettings | null
  display_refresh_minutes: number
  display_free_headline: string
  display_free_preopen_headline: string
  display_free_note: string
  display_free_messages: string[]
}

export interface ReferralSourceCount {
  source: string
  count: number
}

export interface CustomerInsight {
  email: string
  name: string
  booking_count: number
  cancelled_count: number
  revenue_cents: number
  last_booking_at?: string
}

export interface InsightsData {
  total_bookings: number
  total_revenue_cents: number
  unique_customers: number
  recent_bookings: number
  bookings_by_status: Record<string, number>
  referral_sources: ReferralSourceCount[]
  customers: CustomerInsight[]
}

export interface TimeSlot {
  start: string
  end: string
  available: boolean
}

export interface AvailabilityResponse {
  date: string
  is_closed: boolean
  closure_reason?: string
  slots: TimeSlot[]
}

export interface AvailableDatesResponse {
  available_dates: string[]
}

export interface BookingPublic {
  id: number
  name: string
  email: string
  start_time: string
  end_time: string
  status: BookingStatus
  cancel_token: string
  created_at: string
}

export interface BookingAdmin extends BookingPublic {
  stripe_setup_intent_id?: string
  stripe_payment_method_id?: string
  stripe_payment_intent_id?: string
  stripe_receipt_url?: string
  amount_cents?: number
  completed_at?: string
  metadata?: Record<string, string>
  reminder_sent?: boolean
  updated_at?: string
  charge_attempts?: number
  last_charge_error?: string
  is_new_user?: boolean | null
  via_secret_link?: boolean
}

export interface PrepareBookingResponse {
  setup_intent_id: string
  setup_intent_client_secret: string
}

export interface FinalizeBookingResponse {
  booking: BookingPublic
}

export interface Closure {
  id: number
  start_date: string
  end_date: string
  all_day: boolean
  start_time?: string
  end_time?: string
  reason?: string
  created_at: string
}

export interface AdminUser {
  id: number
  username: string
  created_at: string
}

export interface AdminUsersResponse {
  users: AdminUser[]
  current_username: string
}

export type DisplayStatus = 'pending' | 'approved' | 'revoked'

export interface Display {
  id: number
  mac_address: string
  friendly_id: string
  name: string
  status: DisplayStatus
  model: string
  firmware_version: string
  battery_voltage: number | null
  battery_low: boolean
  rssi: number | null
  width: number | null
  height: number | null
  last_seen_at: string | null
  last_ip: string
  approved_at: string | null
  created_at: string
}

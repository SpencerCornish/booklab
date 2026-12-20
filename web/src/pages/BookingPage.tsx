import { useEffect, useRef, useState } from 'react'
import { format, parseISO } from 'date-fns'
import { loadStripe, type Stripe } from '@stripe/stripe-js'
import { Elements, CardElement, useStripe, useElements } from '@stripe/react-stripe-js'
import { Link, useParams } from 'react-router'
import { DatePicker } from '../components/DatePicker'
import { TimeSlotPicker } from '../components/TimeSlotPicker'
import { Footer } from '../components/Footer'
import {
  getPublicSettings,
  getAvailability,
  getAvailableDates,
  prepareBooking,
  createBooking,
  verifySecretLink,
  ApiError,
} from '../lib/api'
import type { PublicSettings, AvailabilityResponse, BookingPublic, NewCustomerRestriction } from '../lib/types'

// Stripe publishable key from env (set in .env or via Vite). Created lazily so
// secret-link visitors never trigger the Stripe script load at all.
let stripePromise: Promise<Stripe | null> | null = null
const getStripePromise = () => {
  if (!stripePromise) {
    stripePromise = loadStripe(import.meta.env.VITE_STRIPE_PUBLISHABLE_KEY ?? '')
  }
  return stripePromise
}

export default function BookingPage() {
  // /book/:secretToken serves the same page in studio-link mode; no token
  // means the standard paid flow.
  const { secretToken } = useParams()

  // null = still checking; false = invalid link; otherwise the link details.
  const [linkState, setLinkState] = useState<
    | { status: 'checking' }
    | { status: 'invalid' }
    | { status: 'valid'; resourceName: string; anyHours: boolean }
  >(secretToken ? { status: 'checking' } : { status: 'valid', resourceName: '', anyHours: false })

  const [settings, setSettings] = useState<PublicSettings | null>(null)

  useEffect(() => {
    getPublicSettings().then(setSettings).catch(console.error)
  }, [])

  useEffect(() => {
    if (!secretToken) return
    let cancelled = false
    verifySecretLink(secretToken)
      .then((res) => {
        if (cancelled) return
        if (res.valid) {
          setLinkState({
            status: 'valid',
            resourceName: res.resource_name ?? '',
            anyHours: res.any_hours ?? false,
          })
        } else {
          setLinkState({ status: 'invalid' })
        }
      })
      .catch((err) => {
        console.error(err)
        if (!cancelled) setLinkState({ status: 'invalid' })
      })
    return () => {
      cancelled = true
    }
  }, [secretToken])

  if (linkState.status === 'checking' || !settings) {
    return (
      <div className="min-h-screen flex items-center justify-center">
        <div className="animate-spin rounded-full h-8 w-8 border-b-2 border-blue-600" />
      </div>
    )
  }

  if (linkState.status === 'invalid') {
    return (
      <div className="min-h-screen flex items-center justify-center px-4">
        <div className="bg-white rounded-2xl shadow-sm border border-gray-100 p-8 max-w-md text-center">
          <div className="w-16 h-16 rounded-full bg-red-100 flex items-center justify-center mx-auto mb-4">
            <svg className="w-8 h-8 text-red-600" fill="none" viewBox="0 0 24 24" stroke="currentColor">
              <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M6 18L18 6M6 6l12 12" />
            </svg>
          </div>
          <h1 className="text-xl font-bold text-gray-900 mb-2">Link no longer valid</h1>
          <p className="text-sm text-gray-500">
            This booking link is invalid or has expired. Please ask the studio for a current link.
          </p>
        </div>
      </div>
    )
  }

  const isSecretLink = !!secretToken

  return (
    <div className="min-h-screen bg-gray-50 flex flex-col">
      <header className="bg-white border-b border-gray-200 px-4 py-5">
        <div className="max-w-2xl mx-auto">
          <h1 className="text-2xl font-bold text-gray-900">
            {isSecretLink ? `Book ${linkState.resourceName} (Studio Artist)` : `Book ${settings.resource_name}`}
          </h1>
          {isSecretLink ? (
            <p className="text-sm text-gray-500 mt-1">Studio booking · No payment required</p>
          ) : (
            <p className="text-sm text-gray-500 mt-1">
              ${(settings.hourly_rate_cents / 100).toFixed(0)}/hr · Payment collected after your session
            </p>
          )}
        </div>
      </header>

      {!isSecretLink && settings.new_customer_restriction && (
        <NewCustomerNotice restriction={settings.new_customer_restriction} />
      )}

      <div className="flex-1">
        {isSecretLink ? (
          // Link mode renders no Stripe wrapper at all — the payment code path
          // is provably absent rather than merely hidden.
          <BookingFormCore
            settings={settings}
            isSecretLink
            secretToken={secretToken!}
            linkAnyHours={linkState.anyHours}
          />
        ) : (
          <Elements stripe={getStripePromise()}>
            <PaidBookingForm settings={settings} />
          </Elements>
        )}
      </div>

      <Footer />
    </div>
  )
}

function NewCustomerNotice({ restriction }: { restriction: NewCustomerRestriction }) {
  // Keyed on the whole restriction so a new window or message shows again.
  const storageKey = `booklab.newCustomerNotice.${restriction.start_date}|${restriction.end_date}|${restriction.message}`
  const [open, setOpen] = useState(() => {
    try {
      return localStorage.getItem(storageKey) !== '1'
    } catch {
      return true
    }
  })

  const buttonRef = useRef<HTMLButtonElement>(null)

  const dismiss = () => {
    try {
      localStorage.setItem(storageKey, '1')
    } catch {
      // Storage unavailable: the notice will show again on the next visit.
    }
    setOpen(false)
  }

  // Move focus into the dialog, keep it there (the button is its only control), and close on Escape.
  useEffect(() => {
    if (!open) return
    const previous = document.activeElement as HTMLElement | null
    buttonRef.current?.focus()
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        dismiss()
      } else if (e.key === 'Tab') {
        e.preventDefault()
        buttonRef.current?.focus()
      }
    }
    document.addEventListener('keydown', onKeyDown)
    return () => {
      document.removeEventListener('keydown', onKeyDown)
      previous?.focus()
    }
  }, [open])

  if (!open) return null

  const formatDate = (iso: string) => format(parseISO(iso), 'MMMM d, yyyy')

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-gray-900/50 px-4">
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby="new-customer-notice-title"
        className="w-full max-w-md rounded-2xl bg-white p-6 shadow-xl"
      >
        <h2 id="new-customer-notice-title" className="text-lg font-bold text-gray-900 mb-2">
          Returning customers only
        </h2>
        <p className="text-sm text-gray-700">{restriction.message}</p>
        <p className="text-sm text-gray-500 mt-3">
          Dates: {formatDate(restriction.start_date)} – {formatDate(restriction.end_date)}
        </p>
        <button
          ref={buttonRef}
          type="button"
          onClick={dismiss}
          className="mt-5 w-full bg-blue-600 text-white rounded-lg py-2.5 font-medium text-sm hover:bg-blue-700 transition-colors"
        >
          OK, got it
        </button>
      </div>
    </div>
  )
}

// The Stripe hooks throw outside an <Elements> provider, so they live in this
// paid-only wrapper. Link mode renders BookingFormCore directly, with no
// Stripe script, provider, or hooks anywhere in the tree.
function PaidBookingForm(props: { settings: PublicSettings }) {
  const stripe = useStripe()
  const elements = useElements()
  return <BookingFormCore {...props} isSecretLink={false} stripeApi={{ stripe, elements }} />
}

function BookingFormCore({
  settings,
  isSecretLink,
  secretToken,
  linkAnyHours,
  stripeApi,
}: {
  settings: PublicSettings
  isSecretLink: boolean
  secretToken?: string
  linkAnyHours?: boolean
  stripeApi?: { stripe: ReturnType<typeof useStripe>; elements: ReturnType<typeof useElements> }
}) {
  const stripe = stripeApi?.stripe ?? null
  const elements = stripeApi?.elements ?? null

  const today = format(new Date(), 'yyyy-MM-dd')
  const [date, setDate] = useState(today)
  const [availability, setAvailability] = useState<AvailabilityResponse | null>(null)
  const [loadingSlots, setLoadingSlots] = useState(false)
  const [selectedStart, setSelectedStart] = useState<string | null>(null)
  const [selectedEnd, setSelectedEnd] = useState<string | null>(null)

  const [name, setName] = useState('')
  const [email, setEmail] = useState('')
  const [phone, setPhone] = useState('')
  const [staffNotes, setStaffNotes] = useState('')
  const [referralSource, setReferralSource] = useState('')
  const [referralSourceOther, setReferralSourceOther] = useState('')
  const [acceptedTerms, setAcceptedTerms] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [success, setSuccess] = useState<BookingPublic | null>(null)
  const submittingRef = useRef(false)
  // Bumped to refetch the slot grid without changing the date (e.g. after a
  // slot conflict, so the taken slot shows as unavailable).
  const [slotsVersion, setSlotsVersion] = useState(0)

  // Self-reported answer to the optional pre-schedule question. null = unanswered.
  // Secret-link bookings skip the gate entirely.
  const [isNewUser, setIsNewUser] = useState<boolean | null>(null)
  const gate = !isSecretLink ? (settings.new_user_gate ?? null) : null
  const gateEnabled = !!gate
  const answered = isSecretLink || !gateEnabled || isNewUser !== null
  const stepOffset = gateEnabled ? 1 : 0

  useEffect(() => {
    if (!answered) return
    let cancelled = false
    setLoadingSlots(true)
    setAvailability(null)
    setSelectedStart(null)
    setSelectedEnd(null)
    getAvailability(date, gateEnabled ? isNewUser === true : undefined, isSecretLink ? secretToken : undefined)
      .then((data) => {
        if (!cancelled) setAvailability(data)
      })
      .catch((err) => {
        if (!cancelled) console.error(err)
      })
      .finally(() => {
        if (!cancelled) setLoadingSlots(false)
      })
    // A date or answer change can start another request before this one finishes.
    return () => {
      cancelled = true
    }
  }, [date, isNewUser, gateEnabled, answered, isSecretLink, secretToken, slotsVersion])

  // Which upcoming days have any bookable time, so the date strip can grey out
  // the rest. Refetched when the answer (and thus the hours that apply) changes.
  const [availableDates, setAvailableDates] = useState<Set<string> | undefined>(undefined)
  useEffect(() => {
    if (!answered) return
    setAvailableDates(undefined)
    let cancelled = false
    getAvailableDates(60, gateEnabled ? isNewUser === true : undefined, isSecretLink ? secretToken : undefined)
      .then((d) => {
        if (!cancelled) setAvailableDates(new Set(d.available_dates))
      })
      .catch(console.error)
    return () => {
      cancelled = true
    }
  }, [isNewUser, gateEnabled, answered, isSecretLink, secretToken])

  // Land on the first bookable day instead of a default that may be greyed out.
  // The backend returns dates ascending, so the set's first value is the earliest.
  useEffect(() => {
    if (!availableDates || availableDates.size === 0) return
    if (availableDates.has(date)) return
    const first = availableDates.values().next().value
    if (first) setDate(first)
  }, [availableDates, date])

  // Dates are YYYY-MM-DD in the booking timezone, so string comparison is a date comparison.
  // The new-customer notice never applies to secret-link bookings.
  const restriction = isSecretLink ? null : settings.new_customer_restriction
  const dateRestricted = !!restriction && date >= restriction.start_date && date <= restriction.end_date

  const handleSlotSelect = (start: string, end: string) => {
    setSelectedStart(start)
    setSelectedEnd(end)
  }

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!selectedStart || !selectedEnd || !answered) return
    if (submittingRef.current) return
    if (!isSecretLink && (!stripe || !elements)) return

    submittingRef.current = true
    setSubmitting(true)
    setError(null)

    try {
      const metadata: Record<string, string> = {}
      if (phone) metadata['Phone'] = phone
      if (staffNotes) metadata['Notes for staff'] = staffNotes
      if (referralSource) {
        metadata['ReferralSource'] = referralSource
        if (referralSource.toLowerCase() === 'other' && referralSourceOther.trim()) {
          metadata['ReferralSourceOther'] = referralSourceOther.trim()
        }
      }

      const newUserParam = gateEnabled ? isNewUser === true : undefined

      if (isSecretLink) {
        // Free studio booking: submit directly, no Stripe handoff at all.
        const { booking } = await createBooking({
          name,
          email,
          metadata,
          start_time: selectedStart,
          end_time: selectedEnd,
          secret_token: secretToken,
        })
        setSuccess(booking)
        return
      }

      const { setup_intent_client_secret, setup_intent_id } = await prepareBooking({
        email,
        start_time: selectedStart,
        end_time: selectedEnd,
        new_user: newUserParam,
      })

      const cardElement = elements!.getElement(CardElement)
      if (!cardElement) throw new Error('Card element not found')

      const { error: stripeError } = await stripe!.confirmCardSetup(setup_intent_client_secret, {
        payment_method: { card: cardElement, billing_details: { name, email } },
      })

      if (stripeError) {
        setError(stripeError.message ?? 'Card setup failed')
        return
      }

      const { booking } = await createBooking({
        setup_intent_id,
        name,
        email,
        metadata,
        start_time: selectedStart,
        end_time: selectedEnd,
        new_user: newUserParam,
      })

      setSuccess(booking)
    } catch (err) {
      setError(err instanceof ApiError ? err.message : 'Something went wrong')
      if (isSecretLink && err instanceof ApiError && err.status === 409) {
        // Someone else took the slot after the grid loaded. Reload it so the
        // taken hours show as unavailable and the artist can pick again.
        setSlotsVersion((v) => v + 1)
      }
    } finally {
      submittingRef.current = false
      setSubmitting(false)
    }
  }

  if (success) {
    return (
      <div className="max-w-2xl mx-auto px-4 py-12 text-center">
        <div className="bg-white rounded-2xl shadow-sm border border-gray-100 p-8">
          <div className="w-16 h-16 rounded-full bg-green-100 flex items-center justify-center mx-auto mb-4">
            <svg className="w-8 h-8 text-green-600" fill="none" viewBox="0 0 24 24" stroke="currentColor">
              <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M5 13l4 4L19 7" />
            </svg>
          </div>
          <h2 className="text-2xl font-bold text-gray-900 mb-2">You're booked!</h2>
          <p className="text-gray-500 mb-1">
            {format(new Date(success.start_time), 'EEEE, MMMM d, yyyy')}
          </p>
          <p className="text-gray-700 font-medium">
            {format(new Date(success.start_time), 'h:mm a')} – {format(new Date(success.end_time), 'h:mm a')}
          </p>
          {isSecretLink ? (
            // Studio bookings send no email, so this page is the only place
            // the artist gets their view/cancel link.
            <>
              <p className="text-sm text-gray-400 mt-4">No payment required.</p>
              <p className="text-sm mt-2">
                <Link to={`/booking/${success.cancel_token}`} className="text-blue-600 hover:text-blue-800 underline">
                  View or cancel this booking
                </Link>
              </p>
            </>
          ) : (
            <p className="text-sm text-gray-400 mt-4">
              A confirmation email has been sent to <strong>{success.email}</strong>.
              Payment will be collected after your session.
            </p>
          )}
        </div>
      </div>
    )
  }

  return (
    <form onSubmit={handleSubmit} className="max-w-2xl mx-auto px-4 py-8 space-y-8">
      {/* Pre-schedule question (optional) */}
      {gate && (
        <section>
          <h2 className="text-sm font-semibold text-gray-500 uppercase tracking-wider mb-3">
            1. Before you book
          </h2>
          <div className="bg-white rounded-2xl border border-gray-200 p-6">
            <fieldset>
              <legend className="text-sm font-medium text-gray-900">{gate.question}</legend>
              <div className="mt-3 grid grid-cols-1 sm:grid-cols-2 gap-2">
                <label
                  className={`flex items-center gap-2 rounded-lg border px-3 py-2.5 text-sm cursor-pointer transition-colors ${
                    isNewUser === false
                      ? 'border-blue-500 bg-blue-50 text-blue-900'
                      : 'border-gray-200 text-gray-700 hover:border-blue-300'
                  }`}
                >
                  <input
                    type="radio"
                    name="new-user"
                    checked={isNewUser === false}
                    onChange={() => setIsNewUser(false)}
                    className="text-blue-600 focus:ring-blue-500"
                  />
                  <span>Yes, I've used it before</span>
                </label>
                <label
                  className={`flex items-center gap-2 rounded-lg border px-3 py-2.5 text-sm cursor-pointer transition-colors ${
                    isNewUser === true
                      ? 'border-blue-500 bg-blue-50 text-blue-900'
                      : 'border-gray-200 text-gray-700 hover:border-blue-300'
                  }`}
                >
                  <input
                    type="radio"
                    name="new-user"
                    checked={isNewUser === true}
                    onChange={() => setIsNewUser(true)}
                    className="text-blue-600 focus:ring-blue-500"
                  />
                  <span>No, I'm new</span>
                </label>
              </div>
            </fieldset>
            {isNewUser === null ? (
              <p className="mt-3 text-xs text-gray-400">Answer to see available times.</p>
            ) : isNewUser ? (
              <p className="mt-3 text-sm text-blue-700">
                New customers book during trainer hours — the available times below reflect that.
              </p>
            ) : null}
          </div>
        </section>
      )}

      {/* Date selection */}
      {answered && (
        <section>
          <h2 className="text-sm font-semibold text-gray-500 uppercase tracking-wider mb-3">
            {stepOffset + 1}. Choose a date
          </h2>
          <DatePicker selected={date} onChange={setDate} availableDates={availableDates} />
        </section>
      )}

      {/* Time slot selection */}
      {answered && (
        <section>
          <h2 className="text-sm font-semibold text-gray-500 uppercase tracking-wider mb-3">
            {stepOffset + 2}. Choose a time
          </h2>
          {!isSecretLink && settings.min_lead_hours > 0 && (
            <p className="text-sm text-gray-500 mb-3">
              Bookings must be made at least {settings.min_lead_hours} {settings.min_lead_hours === 1 ? 'hour' : 'hours'} in advance.
            </p>
          )}
          {isSecretLink && linkAnyHours && (
            <p className="text-sm text-gray-500 mb-3">
              Studio access is available 24/7 for this link.
            </p>
          )}
          {loadingSlots ? (
            <div className="flex items-center gap-2 text-gray-400 py-4">
              <div className="animate-spin rounded-full h-5 w-5 border-b-2 border-gray-400" />
              <span className="text-sm">Loading availability…</span>
            </div>
          ) : availability?.is_closed ? (
            <div className="rounded-xl bg-amber-50 border border-amber-200 px-4 py-3 text-amber-800 text-sm">
              This date is closed{availability.closure_reason ? `: ${availability.closure_reason}` : ''}.
            </div>
          ) : isNewUser === true && availability && availability.slots.length === 0 ? (
            <div className="rounded-xl bg-amber-50 border border-amber-200 px-4 py-3 text-amber-800 text-sm">
              No trainer availability on this date. Try another day.
            </div>
          ) : (
            <>
              {dateRestricted && (
                <div className="rounded-xl bg-amber-50 border border-amber-200 px-4 py-3 text-amber-800 text-sm mb-3">
                  <p className="font-medium">Returning customers only on this date</p>
                  <p className="mt-0.5">{restriction.message}</p>
                </div>
              )}
              <TimeSlotPicker
                slots={availability?.slots ?? []}
                selectedStart={selectedStart}
                selectedEnd={selectedEnd}
                minHours={settings.min_hours}
                maxHours={settings.max_hours}
                onSelect={handleSlotSelect}
                onClear={() => { setSelectedStart(null); setSelectedEnd(null) }}
              />
            </>
          )}
        </section>
      )}

      {/* Estimated total (paid flow only — link bookings are free) */}
      {answered && !isSecretLink && selectedStart && selectedEnd && (() => {
        const hours = Math.max(1, Math.round(
          (new Date(selectedEnd).getTime() - new Date(selectedStart).getTime()) / 3600000
        ))
        const total = (hours * settings.hourly_rate_cents / 100).toFixed(2)
        return (
          <div className="rounded-xl bg-blue-50 border border-blue-100 px-4 py-3 flex items-center justify-between">
            <span className="text-sm text-blue-800 font-medium">
              Estimated total · {hours} hr{hours !== 1 ? 's' : ''}
            </span>
            <span className="text-lg font-bold text-blue-900">${total}</span>
          </div>
        )
      })()}

      {/* Booking details */}
      {answered && selectedStart && selectedEnd && (
        <section>
          <h2 className="text-sm font-semibold text-gray-500 uppercase tracking-wider mb-3">
            {stepOffset + 3}. Your details
          </h2>
          <div className="bg-white rounded-2xl border border-gray-200 p-6 space-y-4">
            <div>
              <label className="block text-sm font-medium text-gray-700 mb-1">Name</label>
              <input
                type="text"
                required
                value={name}
                onChange={(e) => setName(e.target.value)}
                className="w-full rounded-lg border border-gray-300 px-3 py-2 text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
                placeholder="Your full name"
              />
            </div>
            <div>
              <label className="block text-sm font-medium text-gray-700 mb-1">Email</label>
              <input
                type="email"
                required
                value={email}
                onChange={(e) => setEmail(e.target.value)}
                className="w-full rounded-lg border border-gray-300 px-3 py-2 text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
                placeholder="you@example.com"
              />
            </div>
            <div>
              <label className="block text-sm font-medium text-gray-700 mb-1">Phone</label>
              <input
                type="tel"
                required
                value={phone}
                onChange={(e) => setPhone(e.target.value)}
                className="w-full rounded-lg border border-gray-300 px-3 py-2 text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
                placeholder="(406) 555-0100"
              />
            </div>
            <div>
              <label className="block text-sm font-medium text-gray-700 mb-1">Notes for staff <span className="text-gray-400 font-normal">(optional)</span></label>
              <textarea
                value={staffNotes}
                onChange={(e) => setStaffNotes(e.target.value)}
                rows={3}
                className="w-full rounded-lg border border-gray-300 px-3 py-2 text-sm focus:outline-none focus:ring-2 focus:ring-blue-500 resize-none"
                placeholder="Anything we should know about your session…"
              />
            </div>

            {settings.referral_sources.length > 0 && !isSecretLink && (
              <div>
                <label className="block text-sm font-medium text-gray-700 mb-1">
                  How did you hear about us? <span className="text-gray-400 font-normal">(optional)</span>
                </label>
                <select
                  value={referralSource}
                  onChange={(e) => {
                    setReferralSource(e.target.value)
                    if (e.target.value.toLowerCase() !== 'other') {
                      setReferralSourceOther('')
                    }
                  }}
                  className="w-full rounded-lg border border-gray-300 px-3 py-2 text-sm focus:outline-none focus:ring-2 focus:ring-blue-500 bg-white"
                >
                  <option value="">Select one…</option>
                  {settings.referral_sources.map((source) => (
                    <option key={source} value={source}>
                      {source}
                    </option>
                  ))}
                </select>
                {referralSource.toLowerCase() === 'other' && (
                  <input
                    type="text"
                    value={referralSourceOther}
                    onChange={(e) => setReferralSourceOther(e.target.value)}
                    className="w-full mt-2 rounded-lg border border-gray-300 px-3 py-2 text-sm focus:outline-none focus:ring-2 focus:ring-blue-500"
                    placeholder="Please tell us more…"
                  />
                )}
              </div>
            )}

            {!isSecretLink && (
              <div>
                <label className="block text-sm font-medium text-gray-700 mb-1">Card</label>
                <div className="rounded-lg border border-gray-300 px-3 py-3">
                  <CardElement
                    options={{
                      style: {
                        base: { fontSize: '14px', color: '#374151', '::placeholder': { color: '#9ca3af' } },
                      },
                    }}
                  />
                </div>
                <p className="text-xs text-gray-400 mt-1">
                  Your card won't be charged until after your session.
                </p>
              </div>
            )}

            {isSecretLink && (
              <p className="text-sm text-green-700 font-medium">
                Free studio booking — no card or payment needed.
              </p>
            )}

            {error && (
              <div className="rounded-lg bg-red-50 border border-red-200 text-red-700 text-sm px-3 py-2">
                {error}
              </div>
            )}

            <label className="flex items-start gap-2 text-sm text-gray-700">
              <input
                type="checkbox"
                required
                checked={acceptedTerms}
                onChange={(e) => setAcceptedTerms(e.target.checked)}
                className="mt-0.5 rounded border-gray-300 text-blue-600 focus:ring-blue-500"
              />
              <span>
                I accept the{' '}
                <a
                  href="/terms"
                  target="_blank"
                  rel="noopener noreferrer"
                  className="text-blue-600 hover:underline"
                >
                  Terms &amp; Conditions
                </a>
                {' & '}
                <a
                  href="/privacy"
                  target="_blank"
                  rel="noopener noreferrer"
                  className="text-blue-600 hover:underline"
                >
                  Privacy Policy
                </a>
              </span>
            </label>

            <button
              type="submit"
              disabled={submitting || (!isSecretLink && !stripe) || !acceptedTerms}
              className="w-full bg-blue-600 text-white rounded-lg py-2.5 font-medium text-sm hover:bg-blue-700 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
            >
              {submitting ? 'Confirming…' : isSecretLink ? 'Confirm Studio Booking' : 'Confirm Booking'}
            </button>
          </div>
        </section>
      )}
    </form>
  )
}

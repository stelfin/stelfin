"use client";

import { motion } from "framer-motion";
import { ArrowUpRight, Check, Prohibit } from "@phosphor-icons/react/dist/ssr";
import { Reveal } from "@/components/interactive/reveal";
import { MaskReveal } from "@/components/interactive/mask-reveal";
import { fadeUp, stagger } from "@/lib/animation/variants";
import { ATTEMPTS, EVIDENCE_URL, FIVE_NETWORKS_TX, txUrl } from "@/lib/data/proof";

// The headline's claim, with its receipts, before anything else is explained.
//
// Every row is a real transaction and the whole row is the link to it. The
// refusals carry the accent and the payments do not: a refusal is the product
// working, and it should not be painted as an error.
const RULES = [
  { term: "alone:500", meaning: "Any one member may pay up to 500 a day." },
  { term: "recipients:G…", meaning: "Only to the addresses you list." },
  { term: "together:2", meaning: "Anything else takes two of you." },
];

export function ProofSection() {
  return (
    <section id="proof" className="border-b border-line bg-bg py-20 md:py-28">
      <div className="mx-auto max-w-[1100px] px-6">
        <div className="max-w-[940px]">
          <MaskReveal
            as="h2"
            text="We tried to break it. The network said no."
            accent="The network said no."
            className="text-[32px] font-medium leading-[1.04] tracking-[-0.02em] text-fg md:text-[38px] lg:text-[48px]"
          />
          <Reveal delay={0.15}>
            <p className="mt-6 max-w-[58ch] text-base leading-relaxed text-fg-muted md:text-lg">
              Your group agrees its rules in one line. They are written into the treasury&rsquo;s own
              account on Stellar, and the network checks every payment against them. Ours too.
            </p>
          </Reveal>
        </div>

        <div className="mt-14 grid gap-14 md:mt-20 lg:grid-cols-[minmax(0,5fr)_minmax(0,7fr)] lg:gap-16">
          <div>
            <h3 className="text-lg font-medium tracking-tight text-fg md:text-xl">The rules, in one message</h3>
            <code className="mt-5 block rounded-surface rounded-bl-sm bg-bg-sunken px-5 py-4 font-mono text-sm leading-relaxed text-fg [overflow-wrap:anywhere]">
              /create-treasury ops alone:500 together:2 recipients:G…
            </code>
            <dl className="mt-7 space-y-5">
              {RULES.map((rule) => (
                <div key={rule.term}>
                  <dt className="font-mono text-sm text-accent">{rule.term}</dt>
                  <dd className="mt-1 text-[15px] leading-relaxed text-fg-muted md:text-base">{rule.meaning}</dd>
                </div>
              ))}
            </dl>
          </div>

          <div>
            <h3 className="text-lg font-medium tracking-tight text-fg md:text-xl">What we sent, and what happened</h3>
            <motion.ul
              initial="hidden"
              whileInView="visible"
              viewport={{ once: true, amount: 0.1 }}
              variants={stagger(0.06, 0)}
              className="mt-5 border-t border-line"
            >
              {ATTEMPTS.map((attempt) => {
                const refused = attempt.outcome === "refused";
                return (
                  <motion.li key={attempt.tx} variants={fadeUp(0, 10)} className="border-b border-line">
                    <a
                      href={txUrl(attempt.tx)}
                      target="_blank"
                      rel="noopener noreferrer"
                      className="group grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-5 py-4 transition-colors duration-300 hover:bg-bg-sunken active:bg-bg-sunken"
                    >
                      <span className="text-[15px] leading-snug text-fg transition-transform duration-300 group-hover:translate-x-2 md:text-base">
                        {attempt.what}
                      </span>
                      <span
                        className={`flex items-center gap-2 pr-1 text-[15px] font-medium transition-transform duration-300 group-hover:-translate-x-2 ${
                          refused ? "text-accent" : "text-fg-subtle"
                        }`}
                      >
                        {refused ? (
                          <Prohibit size={18} weight="bold" aria-hidden="true" />
                        ) : (
                          <Check size={18} weight="bold" aria-hidden="true" />
                        )}
                        {refused ? "Refused" : "Paid"}
                        <ArrowUpRight size={15} aria-hidden="true" className="text-fg-subtle" />
                        <span className="sr-only">(opens the transaction in a new tab)</span>
                      </span>
                    </a>
                  </motion.li>
                );
              })}
            </motion.ul>
            <p className="mt-4 text-sm leading-relaxed text-fg-subtle">
              Every row is a real transaction on Stellar&rsquo;s test network.{" "}
              <a
                href={EVIDENCE_URL}
                target="_blank"
                rel="noopener noreferrer"
                className="font-medium text-accent underline-offset-4 hover:underline"
              >
                Run it yourself
              </a>
            </p>
          </div>
        </div>

        <div className="mt-16 grid gap-5 border-t border-line pt-10 md:mt-20 md:pt-12 lg:grid-cols-[minmax(0,5fr)_minmax(0,7fr)] lg:gap-16">
          <h3 className="text-2xl font-medium tracking-tight text-fg md:text-[28px]">
            Five people, five networks, one signature
          </h3>
          <div className="max-w-[60ch] text-[15px] leading-relaxed text-fg-muted md:text-base">
            <p>
              In a recorded test, one member paid addresses on Base, Arc, Avalanche, Optimism and
              Polygon at once, from one treasury and under the same kind of rules. All five payments
              arrived.{" "}
              <a
                href={txUrl(FIVE_NETWORKS_TX)}
                target="_blank"
                rel="noopener noreferrer"
                className="font-medium text-accent underline-offset-4 hover:underline"
              >
                See the payment
              </a>
            </p>
            <p className="mt-4 text-fg-subtle">
              Not switched on in the public bot yet. And from the chat, for now, you can only make the
              payments one member may make alone. None of this has been audited.
            </p>
          </div>
        </div>
      </div>
    </section>
  );
}

package cs

import (
	"cmp"
	"fmt"
	"log/slog"
	"math"

	"slices"

	"golang.org/x/exp/maps"
)

// Generate a turn after all players submit their orders.
type turnGenerator struct {
	game             *FullGame
	log              *slog.Logger
	scorePopulations map[*Planet]planetScorePopulation
	colonistDrops    invader // colonists dropped on planets this phase, resolved together
}

type planetScorePopulation struct {
	playerNum int
	colonists int
}

func newTurnGenerator(game *FullGame) turnGenerator {
	turnLogger := slog.Default().With(
		slog.Int64("GameID", game.ID),
		slog.String("GameName", game.Name),
		slog.Int("Year", game.Year+1), // log for next turn
	)
	t := turnGenerator{game: game, log: turnLogger, colonistDrops: newInvader()}

	t.game.Universe.setLogger(turnLogger)
	t.game.Universe.buildMaps(game.Players)

	return t
}

// generate a new turn
// TODO: add more error handling. A failed turn generation is easier to fix than
// a corrupt game
func (t *turnGenerator) generateTurn() error {
	t.log.Debug("begin generating turn")
	t.game.Year++

	// reset players for start of the turn
	for _, player := range t.game.Players {
		player.clearTransientIntel()
		player.incrementReportAge()
		player.Messages = []PlayerMessage{}
		player.BattleRecords = []BattleRecord{}
		player.leftoverResources = 0
		player.techLevelGained = false
		player.acquirablePartGained = false
		player.TechsJustGained = []*Tech{}
	}

	t.computeSpecs()
	t.packetInit()
	t.planetInit()

	for _, base := range t.game.Starbases {
		base.noHeal = false
	}

	// wp0 tasks
	t.fleetInit()
	t.fleetByHandTransfers()
	t.fleetScrap()
	t.fleetUnload()
	t.fleetColonize()
	t.resolveColonistDrops()
	t.fleetLoad()
	t.fleetMerge()
	t.fleetRoute()
	t.fleetMarkWaypointsProcessed()

	// move stuff through space
	t.packetMove(false)
	t.mysteryTraderMove()
	t.fleetMove()
	t.fleetRadiatingEngineDieoff()
	t.fleetReproduce()
	t.decaySalvage()
	t.decayPackets(false)
	t.detonateMines()
	t.fleetRemoteMineAR() // sort of a wp1 task, for AR races it happens before production and works on the turn of arrival
	t.planetMine()
	if err := t.planetProduction(); err != nil {
		return err
	}
	researchBudget := t.getResearchBudget() // production fixes the research budget before population growth
	t.planetGrow()
	if err := t.playerResearch(researchBudget); err != nil {
		return err
	}
	t.wormholeJiggle()   // wormholes move after production, like the original
	t.packetMove(true)   // move packets built this turn
	t.decayPackets(true) // decay packets built this turn
	t.fleetRefuel()      // refuel after production so fleets will refuel at planets that just built a starbase this turn
	t.randomCometStrike()
	t.randomMineralDeposit()
	t.randomPlanetaryChange()
	t.captureScorePopulations()
	t.fleetBattle()
	t.fleetBomb()
	if err := t.mysteryTraderMeet(); err != nil {
		return err
	}
	t.mysteryTraderSpawn()

	// wp1 tasks
	t.fleetRemoteMine() // remote mine for normal miners
	t.fleetUnload()
	t.fleetColonize() // colonize wp1 after arriving at a planet
	t.resolveColonistDrops()
	t.fleetScrap()
	t.fleetLoad()
	t.decayMines()
	t.fleetLayMines()
	t.fleetTransferOwner()
	t.fleetMerge()
	t.fleetRoute()
	t.fleetNotifyIdle()

	// do some final stuff like instaforming and repairing
	t.fleetSweepMines()
	t.fleetRepair()
	t.permaform()
	t.instaform()
	t.fleetRemoteTerraform()

	// reset all players
	// and do player specific things like scanning
	// and patrol orders
	t.computeSpecs()           // make sure our specs are up to date
	t.game.updateTokenCounts() // update token counts
	if err := t.scan(); err != nil {
		return err
	}

	t.deliverMail()

	// notify about battles
	t.checkBattleReports()

	// as a last turn step, calculate scores and check for victories
	t.calculateScores()
	t.checkDeath()

	// merges and splits during the turn record by hand transfers. Next turn's by hand transfers start fresh
	for _, player := range t.game.Players {
		player.CargoTransfers = CargoTransfers{}
	}

	t.game.State = GameStateWaitingForPlayers

	t.log.Info("generated turn")
	return nil
}

// deliverMail gives each player the mail other players wrote them this year
func (t *turnGenerator) deliverMail() {
	for _, sender := range t.game.Players {
		for _, mail := range sender.PendingMail {
			for _, player := range t.game.Players {
				if !mail.SentTo(player.Num) {
					continue
				}
				// a player can get mail from a player they haven't met, so they need to know who it is from
				if player.Num != sender.Num {
					newDiscoverer(t.log, player).discoverPlayer(sender)
				}
				messager.playerMail(player, mail)
			}
		}
		sender.PendingMail = nil
	}
}

// update all planet specs with the latest info
// useful before turn generation and after building
func (t *turnGenerator) computeSpecs() {
	t.game.computeSpecs()
}

// fleetInit will reset any fleet data before processing
func (t *turnGenerator) fleetInit() {
	for _, fleet := range t.game.Fleets {
		// age this fleet by 1 year
		fleet.Age++

		// remove previous position, it will be reset on move
		fleet.PreviousPosition = nil
		fleet.warped = false
		fleet.noHeal = false
		fleet.jumpedFrom = nil

		wp0 := &fleet.Waypoints[0]
		wp0.processed = false

		if wp0.Task == WaypointTaskTransport {
			wp0.WaitAtWaypoint = false
		}

		// fix any bad cargo from earlier bugs
		fleet.Cargo = fleet.Cargo.MinZero()
	}
}

// fleetByHandTransfers settles any by hand cargo transfers players made with things they don't own.
// Loads are settled for all players before unloads
func (t *turnGenerator) fleetByHandTransfers() {
	cargoTransferer := newCargoTransferer(t.log, t.game)

	locations := []*byHandLocation{}
	for _, player := range t.game.Players {
		locations = append(locations, cargoTransferer.byHandLocations(player)...)
	}

	for _, location := range locations {
		for _, s := range location.settlements {
			t.sendByHandResults(location.player, cargoTransferer.settleByHandLoads(s))
		}
	}

	// follow any cargo players didn't get from their loads to where they moved it
	for _, location := range locations {
		if len(location.shortfalls) > 0 {
			t.sendByHandResults(location.player, cargoTransferer.replayByHandShortfalls(location))
		}
	}

	for _, location := range locations {
		for _, s := range location.settlements {
			t.sendByHandResults(location.player, cargoTransferer.settleByHandUnloads(s))
		}
	}

	// resolve any by hand invasions
	t.queueColonistDrops(cargoTransferer.invader)

	// all transfers are processed
	for _, player := range t.game.Players {
		player.CargoTransfers = CargoTransfers{}
	}
}

// sendByHandResults lets the player know about any by hand transfers that didn't go through
func (t *turnGenerator) sendByHandResults(player *Player, results []byHandResult) {
	for _, result := range results {
		if result.fleet == nil {
			continue
		}
		messager.fleetByHandTransferIncomplete(player, result.fleet, result.target, result.cargoType, result.transferred, result.wanted, result.status)
	}
}

// queue colonist drops so by hand transfers, unloads and colonizers in a waypoint phase are resolved together
func (t *turnGenerator) queueColonistDrops(drops invader) {
	for _, invasions := range drops.invasionsByPlanet {
		for _, inv := range invasions {
			t.colonistDrops.addInvasion(inv)
		}
	}
}

// resolveColonistDrops resolves all colonist drops (invasions and colonizations) queued this phase.
// Every player dropping on the same planet is resolved together, so there is a single outcome per planet.
func (t *turnGenerator) resolveColonistDrops() {
	// resolve the combat for every planet. There is one result per attacking player,
	// grouped by planet, and none of them have been applied to the planets yet
	results := t.colonistDrops.resolveInvasions(&t.game.Rules)
	t.colonistDrops = newInvader()

	// Loop 1: report each attacker's result. This happens before any planet changes
	// so the messages and discoveries use the original owner. Colonizations of
	// unowned planets have no defender, so they only get a log here
	for _, inv := range results {
		defenderNum := 0
		if inv.defender != nil {
			defenderNum = inv.defender.Num
		}
		t.log.Debug("planet invaded",
			slog.Int("Defender", defenderNum),
			slog.Int("Attacker", inv.attacker.Num),
			slog.String("Fleet", inv.fleetDescription()),
			slog.String("Planet", inv.planet.Name),
			slog.Bool("Colonization", inv.colonization),
			slog.Int("Attackers", inv.attackers),
			slog.Int("Defenders", inv.defenders),
			slog.Int("RemainingAttackers", inv.remainingAttackers),
			slog.Int("RemainingDefenders", inv.remainingDefenders),
			slog.Bool("AttackerWon", inv.successful),
			slog.Bool("Uninhabited", inv.uninhabited),
		)
		if inv.defender == nil {
			continue
		}
		defender, attacker, planet := inv.defender, inv.attacker, inv.planet
		if defender != attacker {
			// the defender learns about the invading fleets and gets an invasion message
			for _, fleet := range inv.fleets {
				for _, token := range fleet.Tokens {
					defender.discoverer.discoverDesign(token.design, defender.Race.Spec.DiscoverDesignOnScan)
				}
				defender.discoverer.discoverFleet(fleet, false)
			}
			messager.planetInvaded(defender, planet, inv.fleetDescription(), attacker, defender, inv.attackers, inv.defenders, inv.attackersKilled, inv.defendersKilled, inv.attackersKilledByDefenses, inv.successful)
		}
		messager.planetInvaded(attacker, planet, inv.fleetDescription(), attacker, defender, inv.attackers, inv.defenders, inv.attackersKilled, inv.defendersKilled, inv.attackersKilledByDefenses, inv.successful)
	}
	// Loop 2: apply one outcome per planet. Each pass takes the group of results for
	// one planet (results[n:end]) and updates the planet once, based on which
	// attacker won, if any
	for n := 0; n < len(results); {
		end := n + 1
		for end < len(results) && results[end].planet == results[n].planet {
			end++
		}
		group, planet := results[n:end], results[n].planet

		// at most one attacker in the group won the planet
		winner := -1
		for j, inv := range group {
			if inv.successful {
				winner = j
				break
			}
		}
		if winner < 0 {
			// nobody won: the defenders hold on with their survivors, or tied
			// attackers wiped each other out and the planet is left uninhabited
			if group[0].uninhabited {
				planet.emptyPlanet()
			} else {
				planet.setPopulation(group[0].remainingDefenders)
			}
		} else {
			// the winner takes the planet with their surviving colonists
			inv := group[winner]
			attacker := inv.attacker
			planet.emptyPlanet()
			planet.PlayerNum = attacker.Num
			planet.setPopulation(inv.remainingAttackers)
			planet.Scanner = attacker.Race.Spec.InnateScanner
			if attacker.Race.Spec.InnateMining {
				planet.Mines = innateMines(attacker.Race.Spec.InnateMinesFactor, planet.GetPopulation())
			}
			if len(attacker.ProductionPlans) > 0 {
				attacker.ProductionPlans[0].Apply(planet)
			}
			if inv.colonization {
				t.log.Debug("colonized planet",
					slog.Int("Player", attacker.Num),
					slog.String("Planet", planet.Name),
					slog.String("Fleet", inv.fleetDescription()),
					slog.Int("Colonists", inv.remainingAttackers),
				)
				for _, fleet := range inv.fleets {
					if fleet.Spec.OrbitalConstructionModule {
						if design := attacker.GetFirstDesign(ShipDesignPurposeStarterColony); design != nil {
							if err := t.buildStarbase(attacker, planet, design); err != nil {
								t.log.Error("failed to build Starter Colony starbase",
									slog.Int("Player", attacker.Num),
									slog.String("Planet", planet.Name),
									slog.Any("err", err),
								)
								messager.error(attacker, err)
							}
						} else {
							t.log.Error("colonizer can't find Starter Colony design",
								slog.Int("Player", attacker.Num),
								slog.String("Fleet", fleet.Name),
								slog.String("Planet", planet.Name),
							)
						}
						break
					}
				}
				messager.planetColonized(attacker, planet)
			}
			if inv.defender != nil && inv.defender != attacker {
				field := newTechTrader().checkInvasionTechTrade(&t.game.Rules, attacker, inv.defender.TechLevels)
				if field != TechFieldNone {
					t.log.Debug("invader gained tech level",
						slog.Int("Attacker", attacker.Num),
						slog.Int("Defender", inv.defender.Num),
						slog.String("Planet", planet.Name),
						slog.String("field", string(field)),
					)
					attacker.techLevelGained = true
					grantTradeResearch(&t.game.Rules, attacker, field)
					messager.playerTechGainedInvasion(attacker, planet, field)
				}
			}
		}
		// now that the planet has its final owner, update the defender's intel and
		// tell colonizers who lost a race for an unowned planet
		for _, inv := range group {
			if inv.defender != nil && inv.defender != inv.attacker {
				inv.defender.discoverer.clearPlanetOwnerIntel(planet)
				inv.defender.discoverer.discoverPlanet(&t.game.Rules, planet, true, true)
			}
			if inv.defender == nil && !inv.successful {
				winnerNum := 0
				if winner >= 0 {
					winnerNum = group[winner].attacker.Num
				}
				messager.planetColonizeContested(inv.attacker, planet, len(group), inv.attackers, winnerNum)
			}
		}
		planet.MarkDirty()
		if planet.Owned() {
			planet.Spec = ComputePlanetSpec(&t.game.Rules, t.game.getPlayer(planet.PlayerNum), planet)
			t.discoverArtifact(planet)
		}
		// attackers who lost learn who holds the planet now, even if their fleets
		// were scrapped or have moved on by the time players scan
		for _, inv := range group {
			if !planet.OwnedBy(inv.attacker.Num) {
				inv.attacker.discoverer.discoverPlanet(&t.game.Rules, planet, false, false)
			}
		}
		n = end
	}
}

// discoverArtifact awards a planet's ancient artifact research bonus to its new owner.
// Artifacts are discovered when colonists take possession, not in the annual
// research pool; SS therefore cannot steal this one-time discovery.
func (t *turnGenerator) discoverArtifact(planet *Planet) {
	if !planet.Owned() || !planet.RandomArtifact {
		return
	}
	planet.RandomArtifact = false
	planet.MarkDirty()
	if !t.game.RandomEvents {
		return
	}
	player := t.game.getPlayer(planet.PlayerNum)
	field := TechFields[t.game.Rules.random.Intn(len(TechFields))]
	bounds := t.game.Rules.RandomArtifactResearchBonusRange
	amount := bounds[0] + t.game.Rules.random.Intn(bounds[1]-bounds[0]+1)
	if planet.GetPopulation() < 1000 {
		amount = amount * planet.GetPopulation() / 1000
	}
	t.log.Debug("player found a research bonus artifact",
		slog.Int("Player", player.Num),
		slog.String("Planet", planet.Name),
		slog.Int("Amount", amount),
		slog.String("Field", string(field)),
	)
	messager.planetBonusResearchArtifact(player, planet, amount, field)
	addFieldResearch(&t.game.Rules, player, field, amount)
}

// scrap a fleet at wp0/wp1
func (t *turnGenerator) fleetScrap() {
	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		wp0 := fleet.Waypoints[0]
		if wp0.Task == WaypointTaskScrapFleet {
			t.scrapFleet(fleet, false)
		}
	}
}

// scrap a fleet giving a planet resources or creating salvage
func (t *turnGenerator) scrapFleet(fleet *Fleet, colonize bool) {
	player := t.game.getPlayer(fleet.PlayerNum)
	planet := t.game.getOrbitingPlanet(fleet)

	cost := fleet.getScrapAmount(&t.game.Rules, player, planet, colonize)

	if planet != nil {
		// scrap over a planet
		planet.Cargo = planet.Cargo.AddMineral(cost.ToMineral())
		// UR bonus resources only come into play for normal scrapping
		// but fleet.getScrapAmount already sets it to 0 regardless
		planet.bonusResources += cost.Resources
		if planet.OwnedBy(player.Num) {
			// add colonists to planet cargo if it's our own planet
			planet.Cargo = planet.Cargo.Add(fleet.Cargo)
		} else {
			// if not our planet, only the minerals in cargo get transferred (bye bye colonists)
			planet.Cargo = planet.Cargo.AddMineral(fleet.Cargo.ToMineral())
		}

		// Check for level/component tech trading.
		// We do this for every token in the fleet - if it's the player's original ships, it won't lead
		// to a tech trade (they obviously have the tech levels required to build it),
		// but if a ship in the fleet was gifted to them before being scrapped,
		// they should be able to gain tech from it
		if planet.Owned() && planet.Spec.HasStarbase && !colonize {
			planetPlayer := t.game.getPlayer(planet.PlayerNum)
			tt := newTechTrader()
			field, acquiredPart := tt.checkFleetTechTrade(&t.game.Rules, planetPlayer, fleet.Tokens)
			if field != TechFieldNone {
				// we gained a level!
				planetPlayer.techLevelGained = true
				grantTradeResearch(&t.game.Rules, planetPlayer, field)
				messager.playerTechGainedScrappedFleet(planetPlayer, planet, fleet.Name, field)

				t.log.Debug("gained tech level from scrapping fleet",
					slog.Int("Player", planetPlayer.Num),
					slog.String("Planet", planet.Name),
					slog.String("Fleet", fleet.Name),
					slog.String("field", string(field)),
				)
			}

			if acquiredPart != nil {
				// we gained a part!
				planetPlayer.acquirablePartGained = true
				if planetPlayer.AcquiredTechs == nil {
					planetPlayer.AcquiredTechs = map[string]bool{}
				}
				planetPlayer.AcquiredTechs[acquiredPart.Name] = true
				messager.playerAcquirablePartGainedScrappedFleet(planetPlayer, planet, fleet.Name, acquiredPart.Name)
				if planetPlayer.HasTech(acquiredPart) {
					planetPlayer.TechsJustGained = append(planetPlayer.TechsJustGained, acquiredPart)
				}

				t.log.Debug("gained tech part from scrapping",
					slog.Int("Player", planetPlayer.Num),
					slog.String("Planet", planet.Name),
					slog.String("Fleet", fleet.Name),
					slog.String("Tech", acquiredPart.Name),
				)
			}
		}
	} else {
		// create salvage
		t.game.getOrCreateSalvage(fleet.Position, player.Num, cost.ToCargo())
	}

	planetName := ""
	if planet != nil {
		planetName = planet.Name
	}

	t.log.Debug("fleet scrapped",
		slog.Int("Player", fleet.PlayerNum),
		slog.String("Planet", planetName),
		slog.String("Fleet", fleet.Name),
		slog.String("Cargo", fmt.Sprintf("%v", fleet.Cargo)),
		slog.String("Scrap", fmt.Sprintf("%v", cost)),
	)

	messager.fleetScrapped(player, fleet, cost, planet)
	t.game.deleteFleet(fleet)
}

// fleetColonize will attempt to colonize planets for any fleets with the Colonize WaypointTask
func (t *turnGenerator) fleetColonize() {
	drops := newInvader()
	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		wp := &fleet.Waypoints[0]

		if !wp.processed && wp.Task == WaypointTaskColonize {
			player := t.game.Players[fleet.PlayerNum-1]

			if wp.TargetType != MapObjectTypePlanet {
				messager.fleetColonizeNonPlanet(player, fleet)
				wp.Task = WaypointTaskNone
				continue
			}

			if wp.TargetNum == None {
				err := fmt.Errorf("%s attempted to colonize a planet but didn't target a planet", fleet.Name)
				t.log.Error("fleet attempted to colonize a planet but didn't target a planet", slog.String("Fleet", fleet.Name), slog.Any("err", err))
				messager.error(player, err)
				wp.Task = WaypointTaskNone
				continue
			}

			planet := t.game.getPlanet(wp.TargetNum)
			if planet.Owned() {
				messager.fleetColonizeOwnedPlanet(player, planet, fleet)
				wp.Task = WaypointTaskNone
				continue
			}

			if !fleet.Spec.Colonizer {
				messager.fleetColonizeWithNoModule(player, fleet)
				wp.Task = WaypointTaskNone
				continue
			}

			if fleet.Cargo.Colonists <= 0 {
				messager.fleetColonizeWithNoColonists(player, fleet)
				wp.Task = WaypointTaskNone
				continue
			}

			drops.addInvasion(invasion{planet: planet, attacker: player, attackers: fleet.Cargo.Colonists * 100, fleets: []*Fleet{fleet}, colonization: true})
			fleet.Cargo.Colonists = 0
			t.scrapFleet(fleet, true)
		}
	}
	t.queueColonistDrops(drops)
}

// fleetUnload executes wp0/wp1 unload transport tasks for fleets
func (t *turnGenerator) fleetUnload() {
	cargoTransferer := newCargoTransferer(t.log, t.game)

	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		player := t.game.getPlayer(fleet.PlayerNum)
		wp := &fleet.Waypoints[0]

		if !wp.processed && wp.Task == WaypointTaskTransport {
			dest, ok := t.game.getCargoHolder(wp.TargetType, wp.TargetNum, wp.TargetPlayerNum)
			if !ok {
				// unload to salvage in deep space
				dest = t.game.getOrCreateSalvage(fleet.Position, player.Num, Cargo{})
				t.log.Debug("created salvage",
					slog.Int("Player", fleet.PlayerNum),
					slog.String("Fleet", fleet.Name),
					slog.String("Position", fleet.Position.String()),
				)
			}

			if dest.Deleted() || dest.GetMapObject().Position != fleet.Position {
				// the target isn't here to transfer with. Tell the player and give up, unless these orders repeat
				messager.fleetTargetLost(player, fleet, wp.TargetName, wp.TargetType)
				if !fleet.RepeatOrders {
					wp.Task = WaypointTaskNone
					wp.TransportTasks = WaypointTransportTasks{}
				}
				continue
			}

			results := cargoTransferer.unload(fleet, dest, wp.TransportTasks)
			t.sendTransportResults(player, fleet, dest, results)
			if planet, ok := dest.(*Planet); ok {
				planet.MarkDirty()
			}
		}
	}

	// resolve any by hand invasions
	t.queueColonistDrops(cargoTransferer.invader)
}

func (t *turnGenerator) fleetLoad() {
	cargoTransferer := newCargoTransferer(t.log, t.game)
	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		player := t.game.getPlayer(fleet.PlayerNum)
		wp := &fleet.Waypoints[0]

		if !wp.processed && wp.Task == WaypointTaskTransport {
			dest, ok := t.game.getCargoHolder(wp.TargetType, wp.TargetNum, wp.TargetPlayerNum)
			if !ok || dest.Deleted() || dest.GetMapObject().Position != fleet.Position {
				// can't load from space
				continue
			}

			results, wait := cargoTransferer.load(fleet, dest, wp.TransportTasks)
			wp.WaitAtWaypoint = wait
			t.sendTransportResults(player, fleet, dest, results)
			if planet, ok := dest.(*Planet); ok {
				planet.MarkDirty()
			}

			// after load, remove the transport task if this isn't a repeating order
			if !fleet.RepeatOrders && !wp.WaitAtWaypoint {
				wp.Task = WaypointTaskNone
				wp.TransportTasks = WaypointTransportTasks{}
			}
		}
	}

	// after load delete any empty salvages or packets
	for _, salvage := range t.game.Salvages {
		// delete this salvage if we emptied it
		if salvage.Cargo == (Cargo{}) {
			t.game.deleteSalvage(salvage)

			t.log.Debug("deleted salvage",
				slog.Int("Player", salvage.PlayerNum),
				slog.String("Salvage", salvage.Name),
			)

		}
	}
	for _, packet := range t.game.MineralPackets {
		// delete this packet if we emptied it
		if packet.Cargo == (Cargo{}) {
			t.game.deletePacket(packet)

			t.log.Debug("deleted packet",
				slog.Int("Player", packet.PlayerNum),
				slog.String("Packet", packet.Name),
			)
		}
	}
}

// sendTransportResults tells the player about cargo a fleet transported at a waypoint, or couldn't
func (t *turnGenerator) sendTransportResults(player *Player, fleet *Fleet, dest CargoHolder, results []cargoTransferResult) {
	for _, result := range results {
		if result.status != CargoTransferStatusNone {
			t.log.Debug("transport cargo failed",
				slog.Int("Player", fleet.PlayerNum),
				slog.String("Fleet", fleet.Name),
				slog.String("Dest", dest.GetMapObject().Name),
				slog.Int("Transfered", result.transferred),
				slog.String("cargoType", result.cargoType.String()),
				slog.Any("status", result.status),
			)
			messager.fleetTransportInvalid(player, fleet, dest, result.cargoType, result.transferred, result.wanted, result.status)
			continue
		}
		if result.transferred != 0 {
			messager.fleetTransportedCargo(player, fleet, dest, result.cargoType, result.transferred)
		}
	}
}

func (t *turnGenerator) fleetMerge() {
	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		wp := &fleet.Waypoints[0]
		if wp.processed || wp.Task != WaypointTaskMergeWithFleet {
			continue
		}

		player := t.game.getPlayer(fleet.PlayerNum)

		if wp.TargetType != MapObjectTypeFleet {
			messager.fleetInvalidMergeNotFleet(player, fleet)
			continue
		}

		target := t.game.getFleet(wp.TargetPlayerNum, wp.TargetNum)
		if target == nil {
			messager.fleetInvalidMergeNotFleet(player, fleet)
			continue
		}
		if target.PlayerNum != fleet.PlayerNum {
			messager.fleetInvalidMergeNotOwned(player, fleet)
			continue
		}

		orderer := NewOrderer()
		_, err := orderer.Merge(&t.game.Rules, player, []*Fleet{target, fleet})
		if err != nil {
			t.log.Error("Failed to merge fleets",
				slog.Any("err", err),
				slog.Int("PlayerNum", player.Num),
				slog.Int("Num", fleet.Num),
				slog.Any("fleet", fleet),
				slog.Any("target", target),
			)
			messager.error(player, err)
			continue
		}

		messager.fleetMerged(player, fleet, target)

		t.log.Debug("fleet merged into target",
			slog.Int("Player", fleet.PlayerNum),
			slog.String("Fleet", fleet.Name),
			slog.String("Target", target.Name),
		)

		// remove this fleet from the universe
		t.game.deleteFleet(fleet)
	}
}

func (t *turnGenerator) fleetRoute() {
	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		wp := &fleet.Waypoints[0]

		if !wp.processed && wp.Task == WaypointTaskRoute {
			player := t.game.Players[fleet.PlayerNum-1]
			planet := t.game.getOrbitingPlanet(fleet)
			if planet == nil || planet.RouteTargetNum == None {
				// no route
				continue
			}

			mo := t.game.getMapObject(planet.RouteTargetType, planet.RouteTargetNum, planet.RouteTargetPlayerNum)
			if mo == nil {
				t.log.Warn("planet route target not found",
					slog.Int("Player", fleet.PlayerNum),
					slog.String("Fleet", fleet.Name),
					slog.String("Planet", planet.Name),
				)
				// wipe this planet's route since it's invalid
				planet.RouteTargetNum = None
				planet.RouteTargetPlayerNum = None
				planet.RouteTargetType = MapObjectTypeNone
				planet.MarkDirty()
				continue
			}

			fleet.AddWaypoint(player, WaypointDest{MO: *mo}, len(fleet.Waypoints)-1, false)
			fleet.Waypoints[len(fleet.Waypoints)-1].Task = WaypointTaskRoute

			messager.fleetRouted(player, fleet, planet, mo)

			t.log.Debug("fleet routed to target",
				slog.Int("Player", fleet.PlayerNum),
				slog.String("Fleet", fleet.Name),
				slog.String("Planet", planet.Name),
				slog.String("Target", mo.Name),
			)

		}
	}
}

// fleetHasStandingOrders is true for a fleet whose last waypoint has a task it keeps doing,
// so it isn't idle when it gets there
func (t *turnGenerator) fleetHasStandingOrders(fleet *Fleet) bool {
	wp0 := fleet.Waypoints[0]
	switch wp0.Task {
	case WaypointTaskTransport, WaypointTaskColonize, WaypointTaskRemoteMining, WaypointTaskScrapFleet, WaypointTaskLayMinefield, WaypointTaskPatrol,
		WaypointTaskTransferFleet:
		return true
	case WaypointTaskRoute:
		// a fleet routed to one of our planets that has a route keeps going
		planet := t.game.getOrbitingPlanet(fleet)
		return planet != nil && planet.OwnedBy(fleet.PlayerNum) && planet.RouteTargetType != MapObjectTypeNone
	}
	return false
}

func (t *turnGenerator) fleetNotifyIdle() {
	// don't notify the first year
	if t.game.Year == t.game.Rules.StartingYear {
		return
	}

	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		// we were just built this turn
		if fleet.Age == 0 {
			continue
		}

		// we are moving/moved
		if len(fleet.Waypoints) > 1 {
			continue
		}

		// if we don't have a previous position, we didn't move this round, don't notify
		if fleet.PreviousPosition == nil {
			continue
		}

		if !t.fleetHasStandingOrders(fleet) {
			player := t.game.getPlayer(fleet.PlayerNum)
			messager.fleetCompletedAssignedOrders(player, fleet)

			t.log.Debug("fleet idle",
				slog.Int("Player", fleet.PlayerNum),
				slog.String("Fleet", fleet.Name),
			)

		}
	}
}

// mark all wp0 as processed so they won't be processed again during wp1 steps
func (t *turnGenerator) fleetMarkWaypointsProcessed() {
	for _, fleet := range t.game.Fleets {
		wp := &fleet.Waypoints[0]
		// like the original game, fleets waiting to load try again after production
		wp.processed = wp.Task != WaypointTaskTransport || !wp.WaitAtWaypoint
	}
}

// planetInit records who owns each planet at the start of the turn
func (t *turnGenerator) planetInit() {
	for _, planet := range t.game.Planets {
		planet.ownerAtTurnStart = Unowned
		if planet.Owned() {
			planet.ownerAtTurnStart = planet.PlayerNum
		}
	}
}

// packetInit will reset any packet data before processing
func (t *turnGenerator) packetInit() {
	for _, packet := range t.game.MineralPackets {
		packet.builtThisTurn = false

		if packet.Cargo.Total() == 0 {
			// this packet was probably snatched away by a player
			t.log.Debug("packet empty",
				slog.Int("Player", packet.PlayerNum),
				slog.String("Packet", packet.Name),
			)
			t.game.deletePacket(packet)
		}
	}
}

// move packets through space
// if builtThisTurn is true, this will only move packets that were built this turn (i.e. just launched)
func (t *turnGenerator) packetMove(builtThisTurn bool) {

	for _, packet := range t.game.MineralPackets {
		if packet.Delete {
			continue
		}
		if packet.builtThisTurn != builtThisTurn {
			continue
		}
		player := t.game.getPlayer(packet.PlayerNum)
		planet := t.game.getPlanet(int(packet.TargetPlanetNum))
		var planetPlayer *Player
		var starbase *Fleet
		if planet.Owned() {
			planetPlayer = t.game.getPlayer(planet.PlayerNum)
			starbase = planet.Starbase
		}

		packet.movePacket(&t.game.Rules, player, planet, planetPlayer)

		t.log.Debug("moved packet",
			slog.Int("Player", packet.PlayerNum),
			slog.String("Packet", packet.Name),
			slog.String("Position", packet.Position.String()),
		)

		if planetPlayer != nil && planet.GetPopulation() == 0 {
			// this planet just got killed by a packet
			if starbase != nil {
				t.game.deleteStarbase(starbase)
				planet.Spec.PlanetStarbaseSpec = PlanetStarbaseSpec{}

				t.log.Debug("packet wiped out planet, deleting starbase",
					slog.Int("Player", planetPlayer.Num),
					slog.String("Packet", packet.Name),
					slog.String("Planet", planet.Name),
				)

			}
		}
	}
}

func (t *turnGenerator) mysteryTraderSpawn() {
	if !t.game.RandomEvents {
		// no mystery traders if no random events
		return
	}

	if len(t.game.MysteryTraders) >= t.game.Rules.MysteryTraderRules.MaxMysteryTraders {
		t.log.Debug("Max MysteryTraders reached, not generating")
		return
	}

	mt := generateMysteryTrader(&t.game.Rules, t.game.Game, t.game.getNextMysteryTraderNum())
	if mt != nil {
		// a mystery trader has spawned!
		t.game.addMysteryTrader(mt)

		// tell all the players
		for _, player := range t.game.Players {
			player.Messages = append(player.Messages, newMysteryTraderMessage(PlayerMessageMysteryTraderDiscovered, mt))
		}

		t.log.Debug("MysteryTrader spawned",
			slog.Int("MysteryTrader", mt.Num),
			slog.String("Position", mt.Position.String()),
			slog.String("Destination", mt.Destination.String()),
		)
	}
}

func (t *turnGenerator) mysteryTraderMove() {
	for _, mt := range t.game.MysteryTraders {
		if mt.Delete {
			continue
		}

		// check for a course change
		changedCourse := mt.change(&t.game.Rules, t.game.Game)
		if changedCourse {
			t.log.Debug("mysteryTrader changed course",
				slog.Int("MysteryTrader", mt.Num),
			)
		}

		originalPosition := mt.Position
		mt.move()
		t.game.moveMysteryTrader(mt, originalPosition)

		t.log.Debug("moved mysteryTrader",
			slog.Int("MysteryTrader", mt.Num),
			slog.Int("WarpSpeed", mt.WarpSpeed),
			slog.String("Start", originalPosition.String()),
			slog.String("End", mt.Position.String()),
		)

		if mt.Position == mt.Destination {
			otherTraders := slices.ContainsFunc(t.game.MysteryTraders, func(other *MysteryTrader) bool { return other != mt && !other.Delete })
			if mt.again(&t.game.Rules, t.game.Game, t.game.GetNumHumanPlayers(), otherTraders) {
				for _, player := range t.game.Players {
					player.Messages = append(player.Messages, newMysteryTraderMessage(PlayerMessageMysteryTraderAgain, mt))
				}
				t.log.Debug("mysteryTrader going again",
					slog.Int("MysteryTrader", mt.Num),
				)
			} else {
				t.log.Debug("mysteryTrader finished",
					slog.Int("MysteryTrader", mt.Num),
				)
				// all done, bye bye trader
				t.game.deleteMysteryTrader(mt)
			}
		}

		// a trader that changed course and then left has nothing left to look at, so only tell
		// players about traders that are still here
		if changedCourse && !mt.Delete {
			for _, player := range t.game.Players {
				player.Messages = append(player.Messages, newMysteryTraderMessage(PlayerMessageMysteryTraderChangedCourse, mt))
			}
		}
	}
}

// fleetMove moves fleets through space.
//
// Fleets pursuing another fleet move in passes after everyone else. Each pass, a pursuer moves up to
// 1/5 of its move toward its target's current position, or the rest of its move once its target is done
// moving, so chains of pursuers follow each other.
func (t *turnGenerator) fleetMove() {
	followers := t.fleetFollow()
	pursuits := []*fleetMove{}

	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}
		if fleet.Starbase {
			continue
		}

		if len(fleet.Waypoints) <= 1 {
			fleet.WarpSpeed = 0
			fleet.Heading = VectorFloat64{}
			continue
		}

		// no move this turn, we wait
		if fleet.Waypoints[0].WaitAtWaypoint {
			continue
		}

		t.updateFleetTarget(fleet)
		wp1 := fleet.Waypoints[1]
		player := t.game.getPlayer(fleet.PlayerNum)
		move := newFleetMove(fleet)

		if wp1.WarpSpeed == StargateWarpSpeed {
			// yeah, gate!
			fleet.gateFleet(&t.game.Rules, t.game.Universe, t.game)
			t.finishFleetMove(move)
			continue
		}

		if interrupted := fleet.startMove(&t.game.Rules, player); interrupted != nil {
			t.fleetMoveInterrupted(fleet, interrupted)
			t.finishFleetMove(move)
			continue
		}

		if wp1.TargetType == MapObjectTypeFleet {
			// pursue this fleet after everyone else moves
			move.target = t.game.getFleet(wp1.TargetPlayerNum, wp1.TargetNum)
			pursuits = append(pursuits, move)
			continue
		}

		if interrupted := fleet.moveStep(&t.game.Rules, t.game.Universe, t.game, move, move.budget); interrupted != nil {
			t.fleetMoveInterrupted(fleet, interrupted)
		}
		if !fleet.Delete {
			fleet.finishMove(t.game.Universe, player, move)
		}
		t.finishFleetMove(move)
	}

	t.fleetPursue(pursuits)
	t.fleetFinishFollow(followers)
}

// fleetFollow gives fleets that reached another fleet to transport or merge with it, and have no other
// orders, that fleet's next waypoint for this turn, so they move with it. Followers can follow other
// followers, up to 8 deep.
func (t *turnGenerator) fleetFollow() []*Fleet {
	isFollowing := func(fleet *Fleet) bool {
		if fleet.Delete || fleet.Starbase || len(fleet.Waypoints) != 1 {
			return false
		}
		wp0 := fleet.Waypoints[0]
		return wp0.TargetType == MapObjectTypeFleet && !wp0.WaitAtWaypoint &&
			(wp0.Task == WaypointTaskTransport || wp0.Task == WaypointTaskMergeWithFleet)
	}

	pending := []*Fleet{}
	for _, fleet := range t.game.Fleets {
		if isFollowing(fleet) {
			pending = append(pending, fleet)
		}
	}

	followers := []*Fleet{}
	for i := 0; i < 8 && len(pending) > 0; i++ {
		waiting := []*Fleet{}
		for _, fleet := range pending {
			wp0 := fleet.Waypoints[0]
			target := t.game.getFleet(wp0.TargetPlayerNum, wp0.TargetNum)
			switch {
			case target == nil || target.Delete:
				// nothing to follow
			case isFollowing(target):
				// follow it once we know where it's going
				waiting = append(waiting, fleet)
			case len(target.Waypoints) > 1 && !target.Waypoints[0].WaitAtWaypoint:
				wp1 := target.Waypoints[1]
				if wp1.TargetType == MapObjectTypeFleet && wp1.TargetPlayerNum == fleet.PlayerNum && wp1.TargetNum == fleet.Num {
					// the target is coming to us
					continue
				}
				// go where it's going, its orders there aren't ours
				wp1.Task = WaypointTaskNone
				wp1.TransportTasks = WaypointTransportTasks{}
				fleet.Waypoints = append(fleet.Waypoints, wp1)
				followers = append(followers, fleet)
			}
		}
		pending = waiting
	}
	return followers
}

// fleetFinishFollow ends the follow for fleets that followed a fleet this turn. They wait where they are for new orders.
func (t *turnGenerator) fleetFinishFollow(followers []*Fleet) {
	for _, fleet := range followers {
		if fleet.Delete {
			continue
		}

		wp0 := fleet.Waypoints[0]
		fleet.targetLocation(t.game.Universe, &wp0)
		wp0.Task = WaypointTaskNone
		wp0.TransportTasks = WaypointTransportTasks{}
		wp0.PartiallyComplete = false
		wp0.WaitAtWaypoint = false
		fleet.Waypoints = []Waypoint{wp0}
		fleet.WarpSpeed = 0
		fleet.Heading = VectorFloat64{}

		messager.fleetFollowedFleet(t.game.getPlayer(fleet.PlayerNum), fleet)
		t.log.Debug("fleet followed fleet",
			slog.Int("Player", fleet.PlayerNum),
			slog.String("Fleet", fleet.Name),
		)
	}
}

// fleetPursue moves fleets pursuing other fleets in up to 10 passes
func (t *turnGenerator) fleetPursue(pursuits []*fleetMove) {
	movesByFleet := make(map[*Fleet]*fleetMove, len(pursuits))
	for _, move := range pursuits {
		movesByFleet[move.fleet] = move
	}

	// a target is done moving if it isn't pursuing anything, or its pursuit is done
	targetDone := func(target *Fleet) bool {
		move, ok := movesByFleet[target]
		return !ok || move.done
	}

	for pass := 1; pass <= 10; pass++ {
		anyMoved := false
		for _, move := range pursuits {
			if move.done {
				continue
			}
			fleet := move.fleet
			target := move.target
			wp1 := &fleet.Waypoints[1]

			switch {
			case target.Delete:
				// target went away, head for where it was last seen
				t.clearWaypointTarget(fleet, wp1)
			case target.jumpedFrom != nil && target.PlayerNum != fleet.PlayerNum:
				// other players' pursuers lose track of a fleet that jumped through a stargate or wormhole
				// and head for where it jumped
				wp1.Position = *target.jumpedFrom
			default:
				wp1.Position = target.Position
			}

			// move 1/5 of our move toward a target still moving, or the rest of our move if it's done
			targetIsDone := target.Delete || targetDone(target)
			step := move.budget - move.moved
			if !targetIsDone {
				step = min(step, math.Ceil(move.budget/5))
			}

			moved := move.moved
			interrupted := fleet.moveStep(&t.game.Rules, t.game.Universe, t.game, move, step)
			if move.moved > moved {
				anyMoved = true
			}

			if interrupted != nil {
				t.fleetMoveInterrupted(fleet, interrupted)
				move.done = true
			} else if move.ranOutOfFuel || move.moved >= move.budget || (fleet.Position == wp1.Position && targetIsDone) {
				// a pursuer that catches a target still moving keeps following it with the rest of its move
				move.done = true
			}

			if move.done {
				t.finishPursuit(move)
			}
		}

		if !anyMoved {
			break
		}
	}

	for _, move := range pursuits {
		if !move.done {
			move.done = true
			t.finishPursuit(move)
		}
	}
}

// finish a pursuer's move after its last pass
func (t *turnGenerator) finishPursuit(move *fleetMove) {
	fleet := move.fleet
	if !fleet.Delete {
		fleet.finishMove(t.game.Universe, t.game.getPlayer(fleet.PlayerNum), move)
	}
	t.finishFleetMove(move)
}

// update a fleet's wp1 with its target's current position, or clear the target if it's gone
func (t *turnGenerator) updateFleetTarget(fleet *Fleet) {
	wp1 := &fleet.Waypoints[1]
	if wp1.TargetNum == None {
		return
	}

	target := t.game.getMapObject(wp1.TargetType, wp1.TargetNum, wp1.TargetPlayerNum)
	if target == nil || target.Delete {
		t.clearWaypointTarget(fleet, wp1)
	} else if target.Position != wp1.Position {
		// update the position
		wp1.Position = target.Position
		t.log.Debug("fleet target moved, updating position",
			slog.Int("Player", fleet.PlayerNum),
			slog.String("Fleet", fleet.Name),
		)
	}
}

// the target of a waypoint went away, keep heading for its last known position
func (t *turnGenerator) clearWaypointTarget(fleet *Fleet, wp *Waypoint) {
	wp.TargetName = ""
	wp.TargetNum = None
	wp.TargetType = MapObjectTypeNone
	wp.TargetPlayerNum = None
	t.log.Debug("fleet target gone, using position only",
		slog.Int("Player", fleet.PlayerNum),
		slog.String("Fleet", fleet.Name),
	)
}

// handle a fleet that hit a minefield or was destroyed by engine strain
func (t *turnGenerator) fleetMoveInterrupted(fleet *Fleet, interrupted *fleetMoveInterrupted) {
	player := t.game.getPlayer(fleet.PlayerNum)
	switch interrupted.reason {
	case fleetMoveInterruptedHitMinefield:
		// damage the fleet in the minefield
		minefield := interrupted.minefield
		minefieldPlayer := t.game.getPlayer(minefield.PlayerNum)
		stats := t.game.Rules.MinefieldStatsByType[minefield.MinefieldType]

		damage := minefield.damageFleet(fleet, player, stats)
		damage.Position = fleet.Position
		minefield.reduceMinefieldOnImpact()
		if minefieldPlayer.Race.Spec.MinefieldsAreScanners {
			// SD races discover the exact fleet makeup
			for _, token := range fleet.Tokens {
				minefieldPlayer.discoverer.discoverDesign(token.design, true)
			}
		}

		// tell the fleet owner and the minefield owner the fleet was hit
		messager.fleetMinefieldHit(player, fleet, minefield, &damage)
		if minefield.PlayerNum != player.Num {
			messager.fleetMinefieldHit(minefieldPlayer, fleet, minefield, &damage)
		}

		// ships destroyed by mines leave salvage behind
		t.dropMinefieldSalvage(fleet, player, &damage)

		t.log.Debug("minefield damaged fleet",
			slog.Int("Player", minefield.PlayerNum),
			slog.String("Minefield", minefield.Name),
			slog.String("Fleet", fleet.Name),
			slog.Int("FleetPlayer", fleet.PlayerNum),
			slog.Int("TotalDamage", damage.Damage),
			slog.Int("ShipsDestroyed", damage.ShipsDestroyed),
			slog.Bool("FleetDestroyed", damage.FleetDestroyed),
		)

	case fleetMoveInterruptedDestroyed:
		t.log.Debug("fleet destroyed due to unsafe warp",
			slog.Int("Player", fleet.PlayerNum),
			slog.String("Fleet", fleet.Name),
			slog.Int("Warp", fleet.Waypoints[1].WarpSpeed),
		)
	}
}

// dropMinefieldSalvage removes ships a minefield destroyed from the fleet and leaves salvage where
// it was hit. If the whole fleet was destroyed, the damage records the salvage so the hit messages,
// which share the damage, point to it instead of the fleet. This runs after the messages are created
// because they need the fleet's ships to describe it.
func (t *turnGenerator) dropMinefieldSalvage(fleet *Fleet, player *Player, damage *MinefieldDamage) {
	if damage.ShipsDestroyed == 0 {
		return
	}
	lostCargo := fleet.removeLostShips(&t.game.Rules, player)
	salvage := t.dropSalvage(fleet.Position, fleet.PlayerNum, lostCargo)
	if damage.FleetDestroyed && salvage != nil {
		damage.SalvageNum = salvage.Num
	}
}

// dropSalvage leaves the minerals from lost cargo as salvage in space. Salvage isn't left on a planet.
// Like Stars!, ships that weren't carrying minerals still leave a little salvage, 0 to 9kT of each mineral.
func (t *turnGenerator) dropSalvage(position Vector, playerNum int, cargo Cargo) *Salvage {
	for _, mo := range t.game.getMapObjectsAtPosition(position) {
		if _, ok := mo.(*Planet); ok {
			return nil
		}
	}
	minerals := Cargo{Ironium: cargo.Ironium, Boranium: cargo.Boranium, Germanium: cargo.Germanium}
	for minerals.Total() <= 0 {
		random := t.game.Rules.random
		minerals = Cargo{Ironium: random.Intn(10), Boranium: random.Intn(10), Germanium: random.Intn(10)}
	}
	salvage := t.game.getOrCreateSalvage(position, playerNum, minerals)
	t.log.Debug("dropped salvage",
		slog.Int("Player", playerNum),
		slog.String("Salvage", salvage.Name),
		slog.String("Cargo", minerals.PrettyString()),
	)
	return salvage
}

// finishFleetMove updates the universe after a fleet's move, deleting it if it lost all its ships
func (t *turnGenerator) finishFleetMove(move *fleetMove) {
	fleet := move.fleet
	player := t.game.getPlayer(fleet.PlayerNum)

	t.log.Debug("moved fleet",
		slog.Int("Player", fleet.PlayerNum),
		slog.String("Fleet", fleet.Name),
		slog.String("Fuel", fmt.Sprintf("%d/%d", fleet.Fuel, fleet.Spec.FuelCapacity)),
		slog.Int("WarpSpeed", fleet.WarpSpeed),
		slog.String("Start", move.start.String()),
		slog.String("End", fleet.Position.String()),
	)

	if fleet.Delete {
		return
	}

	// update the game dictionaries with this fleet's new position
	t.game.moveFleet(fleet, move.start)

	// ships lost to minefields or overgating take their share of cargo and fuel with them
	fleet.removeLostShips(&t.game.Rules, player)
	if len(fleet.Tokens) == 0 {
		t.log.Debug("deleted fleet after move",
			slog.Int("Player", fleet.PlayerNum),
			slog.String("Fleet", fleet.Name),
		)
		t.game.deleteFleet(fleet)
		return
	}

	// make sure we don't have extra fuel if we lost ships during movement
	fleet.Spec = ComputeFleetSpec(&t.game.Rules, player, fleet)
	fleet.reduceFuelToMax()

}

// kill off colonists on fleets from radiation poisoning.
// TODO: Make this part of the TechHullComponent
func (t *turnGenerator) fleetRadiatingEngineDieoff() {
	// https://wiki.starsautohost.org/wiki/Radiating_Ramscoop
	// DeathRate/Year % = int ((86 - C)/2)
	// where C is the center of your Rad Hab range (mR)
	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		// no radiation in this fleet, no colonists to kill, or the engines didn't run this turn
		if !fleet.Spec.Radiating || fleet.Cargo.Colonists == 0 || !fleet.warped {
			continue
		}

		player := t.game.getPlayer(fleet.PlayerNum)
		if player.Race.IsImmune(Rad) {
			// rad immune races could care less about engine radiation
			continue
		}

		habCenter := player.Race.Spec.HabCenter
		if habCenter.Rad >= t.game.Rules.RadiatingImmune {
			// race has high enough of a hab center to be unaffected by radiation
			continue
		}
		// DeathRate % = int((86 - C) / 2)
		deathRate := math.Floor(float64(t.game.Rules.RadiatingImmune+1-habCenter.Rad)/2) / 100

		killed := max(1, int(deathRate*float64(fleet.Cargo.Colonists)))
		fleet.Cargo.Colonists -= killed

		// Message the player
		messager.fleetRadiatingEngineDieoff(player, fleet, killed*100)

		t.log.Debug("fleet radiation dieoff",
			slog.Int("Player", fleet.PlayerNum),
			slog.String("Fleet", fleet.Name),
		)
	}
}

// AR freighters only lose colonists to warp acceleration when carrying more than this many (in kT)
const freighterDieoffMinColonists = 10

func (t *turnGenerator) fleetReproduce() {
	for _, fleet := range t.game.Fleets {
		if fleet.Delete || fleet.Cargo.Colonists == 0 {
			continue
		}

		// check if this player's freighters reproduce
		player := t.game.getPlayer(fleet.PlayerNum)
		fg := player.Race.Spec.FreighterGrowth
		if fg.GrowthFactor == 0 {
			continue
		}

		var growth int
		if fg.Absolute {
			// colonists only die off (AR) from the rigors of warp acceleration, when the fleet
			// made a warp move with more than 1000 colonists aboard
			if fg.GrowthFactor < 0 && (!fleet.warped || fleet.Cargo.Colonists <= freighterDieoffMinColonists) {
				continue
			}
			// calculate absolute pop growth on fleets
			growth = int(math.Round(fg.GrowthFactor * float64(fleet.Cargo.Colonists)))
		} else {
			// Calculate relative pop growth based on growth rate
			growth = int(fg.GrowthFactor * float64(fleet.Cargo.Colonists*player.Race.GrowthRate) / 100)
			if growth == 0 && fg.GrowthFactor > 0 && player.Race.GrowthRate > 0 {
				// too few colonists to grow every year, but one year in three they still gain 100
				if t.game.Rules.random.Intn(3) != 0 {
					continue
				}
				growth = 1
			}
		}
		if growth == 0 {
			// no growth or death, too little pop
			continue
		}
		startingColonists := fleet.Cargo.Colonists
		fleet.Cargo.Colonists = max(0, fleet.Cargo.Colonists+growth)
		over := max(0, fleet.Cargo.Total()-fleet.Spec.CargoCapacity)

		planet := t.game.getOrbitingPlanet(fleet)
		if over > 0 {
			// remove excess colonists, dumping them onto our own planets if possible
			fleet.Cargo.Colonists = fleet.Cargo.Colonists - over
			if planet != nil && planet.OwnedBy(fleet.PlayerNum) {
				// add colonists to the planet this fleet is orbiting
				planet.Cargo.Colonists = planet.Cargo.Colonists + over
			}
		}

		// Send the appropriate message to the player
		if growth > 0 {
			messager.fleetReproduce(player, fleet, growth*100, planet, over)

			t.log.Debug("fleet reproduced",
				slog.Int("Player", fleet.PlayerNum),
				slog.String("Fleet", fleet.Name),
				slog.Int("Growth", growth),
				slog.Int("StartingColonists", startingColonists),
				slog.Int("Colonists", fleet.Cargo.Colonists),
				slog.Int("Pop overflow", over),
			)
		} else {
			messager.fleetDieOff(player, fleet, growth*100)
			t.log.Debug("fleet died off",
				slog.Int("Player", fleet.PlayerNum),
				slog.String("Fleet", fleet.Name),
				slog.Int("StartingColonists", startingColonists),
				slog.Int("Colonists", fleet.Cargo.Colonists),
				slog.Int("Deaths", growth),
			)
		}
	}
}

// decay each salvage and remove it from the universe if it's empty
func (t *turnGenerator) decaySalvage() {
	for _, salvage := range t.game.Salvages {
		beforeCargo := salvage.Cargo
		salvage.decay(&t.game.Rules)

		t.log.Debug("decayed salvage",
			slog.Int("Player", salvage.PlayerNum),
			slog.String("Salvage", salvage.Name),
			slog.String("CargoBefore", beforeCargo.PrettyString()),
			slog.String("CargoAfter", salvage.Cargo.PrettyString()),
		)
		if (salvage.Cargo == Cargo{}) {
			t.game.deleteSalvage(salvage)

			t.log.Debug("deleted salvage",
				slog.Int("Player", salvage.PlayerNum),
				slog.String("Salvage", salvage.Name),
			)
		}
	}
}

// Decay mineral packets in flight
func (t *turnGenerator) decayPackets(builtThisTurn bool) {
	for _, packet := range t.game.MineralPackets {
		if packet.Delete {
			continue
		}
		if packet.builtThisTurn != builtThisTurn {
			continue
		}

		player := t.game.getPlayer(packet.PlayerNum)
		// decay based on the distance traveled this turn
		packet.decay(&t.game.Rules, &player.Race, packet.distanceTravelled/float64(packet.WarpSpeed*packet.WarpSpeed))
		t.log.Debug("decayed packet",
			slog.Int("Player", packet.PlayerNum),
			slog.String("Packet", packet.Name),
			slog.String("Cargo", packet.Cargo.PrettyString()),
		)
		// delete empty packets
		if packet.Cargo.Total() == 0 {
			t.game.deletePacket(packet)
			t.log.Debug("deleted packet",
				slog.Int("Player", packet.PlayerNum),
				slog.String("Packet", packet.Name),
			)
		}
	}
}

// jiggle, degrade, and jump wormholes
func (t *turnGenerator) wormholeJiggle() {
	if len(t.game.Wormholes) == 0 {
		return
	}

	planetPositions := make([]Vector, len(t.game.Planets))
	wormholePositions := make([]Vector, len(t.game.Wormholes))

	for _, wormhole := range t.game.Wormholes {
		originalPosition := wormhole.Position
		wormhole.jiggle(t.game.Area, t.game.Universe, t.game.Rules.random)
		t.game.moveWormhole(wormhole, originalPosition)

		wormhole.degrade()
		if wormhole.shouldJump(t.game.Rules.random) {
			// this wormhole jumped. We actually delete the previous one and create a new one. This way scanner history is reset
			position, _, err := generateWormhole(t.game.Universe, t.game.Area, t.game.Rules.random, planetPositions, wormholePositions, t.game.Rules.WormholeMinPlanetDistance)
			if err != nil {
				// don't kill turn generation over this, just move on without a new wormhole
				t.log.Error("failed to generate new wormhole after wormhole jump", slog.Any("err", err))
				continue
			}

			// create the new wormhole
			companion := t.game.Universe.getWormhole(wormhole.DestinationNum)
			newWormhole := t.game.createWormhole(&t.game.Rules, position, WormholeStabilityRockSolid, companion)

			// queue the old wormhole for deletion and add the new wormhole to the universe
			t.game.deleteWormhole(wormhole)

			t.log.Debug("generated new wormhole after jump", slog.Int("num", newWormhole.Num), slog.Any("position", newWormhole.Position))
		}

		// update the spec
		wormhole.Spec = computeWormholeSpec(wormhole, &t.game.Rules)
	}
}

// SD races can detonate a minefield
func (t *turnGenerator) detonateMines() {
	for _, minefield := range t.game.Minefields {
		if !minefield.Detonate {
			continue
		}

		stats := t.game.Rules.MinefieldStatsByType[minefield.MinefieldType]
		if !stats.CanDetonate {
			continue
		}

		minefieldPlayer := t.game.getPlayer(minefield.PlayerNum)
		fleetsWithin := t.game.fleetsWithin(minefield.Position, minefield.Radius())
		for _, fleet := range fleetsWithin {
			fleetPlayer := t.game.getPlayer(fleet.PlayerNum)
			damage := minefield.damageFleet(fleet, fleetPlayer, stats)
			damage.Position = fleet.Position

			if damage.noDamage() {
				// no damage, probably immune
				continue
			}

			if minefieldPlayer.Race.Spec.MinefieldsAreScanners && minefieldPlayer.Num != fleet.PlayerNum {
				// SD races discover the exact fleet makeup
				for _, token := range fleet.Tokens {
					// SD races discover the exact fleet makeup
					minefieldPlayer.discoverer.discoverDesign(token.design, true)
				}
			}

			messager.fleetMinefieldHit(fleetPlayer, fleet, minefield, &damage)
			if minefield.PlayerNum != fleetPlayer.Num {
				messager.fleetMinefieldHit(minefieldPlayer, fleet, minefield, &damage)
			}

			t.dropMinefieldSalvage(fleet, fleetPlayer, &damage)

			t.log.Debug("minefield detonation damaged fleet",
				slog.Int("Player", minefield.PlayerNum),
				slog.String("Minefield", minefield.Name),
				slog.String("Fleet", fleet.Name),
				slog.Int("FleetPlayer", fleet.PlayerNum),
				slog.Int("TotalDamage", damage.Damage),
				slog.Int("ShipsDestroyed", damage.ShipsDestroyed),
				slog.Bool("FleetDestroyed", damage.FleetDestroyed),
			)
			if damage.FleetDestroyed {
				t.game.deleteFleet(fleet)
			}
		}

		// reduce minefield after detonation
		minefield.NumMines -= minefield.NumMines / 4

		t.log.Debug("detonated minefield",
			slog.Int("Player", minefield.PlayerNum),
			slog.String("Minefield", minefield.Name),
			slog.Int("NumMines", minefield.NumMines),
		)
	}
}

// mine all owned planets for minerals
func (t *turnGenerator) planetMine() {
	for _, planet := range t.game.Planets {
		if planet.Owned() {
			planet.mine(&t.game.Rules, planet.Spec.MiningOutput, planet.Mines)
			t.log.Debug("planet mined",
				slog.Int("Player", planet.PlayerNum),
				slog.String("Planet", planet.Name),
				slog.String("Minerals", planet.Spec.MiningOutput.PrettyString()),
			)
		}
	}
}

// remote mine AR-owned planets with remote mining fleets in orbit
func (t *turnGenerator) fleetRemoteMineAR() {
	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		wp0 := &fleet.Waypoints[0]
		if wp0.Task != WaypointTaskRemoteMining {
			continue
		}
		player := t.game.getPlayer(fleet.PlayerNum)
		planet := t.game.getOrbitingPlanet(fleet)

		// can't remote mine deep space
		if planet == nil {
			messager.fleetRemoteMineDeepSpace(player, fleet)
			wp0.Task = WaypointTaskNone
			continue
		}

		// no miners no minerals
		if fleet.Spec.MiningRate == 0 {
			messager.fleetRemoteMineNoMiners(player, fleet, planet)
			fleet.Waypoints[0].Task = WaypointTaskNone
			continue
		}

		// If this is our own planet, remote mine it (happens earlier than normal)
		if planet.OwnedBy(fleet.PlayerNum) && player.Race.Spec.CanRemoteMineOwnPlanets {
			t.remoteMine(fleet, player, planet)
		}
	}
}

// remote mine planets
func (t *turnGenerator) fleetRemoteMine() {
	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		wp0 := &fleet.Waypoints[0]
		if wp0.Task != WaypointTaskRemoteMining {
			continue
		}

		player := t.game.getPlayer(fleet.PlayerNum)
		planet := t.game.getOrbitingPlanet(fleet)

		// Skip AR self remote mining (since it's already been covered prior)
		if planet != nil && planet.OwnedBy(fleet.PlayerNum) && player.Race.Spec.CanRemoteMineOwnPlanets {
			continue
		}

		// can't remote mine deep space
		if planet == nil {
			messager.fleetRemoteMineDeepSpace(player, fleet)
			wp0.Task = WaypointTaskNone
			continue
		}

		if planet.Owned() {
			messager.fleetRemoteMineInhabited(player, fleet, planet)
			wp0.Task = WaypointTaskNone
			continue
		}

		if fleet.Spec.MiningRate == 0 {
			messager.fleetRemoteMineNoMiners(player, fleet, planet)
			fleet.Waypoints[0].Task = WaypointTaskNone
			continue
		}

		if fleet.PreviousPosition != nil {
			// just got here this turn; don't mine
			continue
		}

		t.remoteMine(fleet, player, planet)
	}
}

// remote mine a planet
func (t *turnGenerator) remoteMine(fleet *Fleet, player *Player, planet *Planet) {
	output := planet.getMineralOutput(&t.game.Rules, fleet.Spec.MiningRate, t.game.Rules.RemoteMiningMineOutput)
	planet.mine(&t.game.Rules, output, fleet.Spec.MiningRate)
	planet.MarkDirty()

	// make sure we know about this planet's cargo after remote mining;
	// mark this fleet as having remote mined so it doesn't get counted twice
	fleet.remoteMined = true
	messager.fleetRemoteMined(player, fleet, planet, output)

	t.log.Debug("fleet remote mined planet",
		slog.Int("Player", fleet.PlayerNum),
		slog.String("Fleet", fleet.Name),
		slog.String("Planet", planet.Name),
		slog.String("Mineral output", output.PrettyString()),
	)
}

// process all owned planets' production queues
func (t *turnGenerator) planetProduction() error {
	for _, planet := range t.game.Planets {
		if !planet.Owned() {
			// unowned planets can't build anything (duh)
			continue
		}

		player := t.game.Players[planet.PlayerNum-1]
		producer := newProducer(t.log, &t.game.Rules, planet, player)
		result, err := producer.produce()
		if err != nil {
			return err
		}

		// Now it's time to handle the fruits of our labor!

		// Send any pre-made error messages as well as installation messages
		if len(result.messages) > 0 {
			player.Messages = append(player.Messages, result.messages...)
		}
		if result.mines > 0 {
			messager.planetBuiltMines(player, planet, result.mines)
		}
		if result.factories > 0 {
			messager.planetBuiltFactories(player, planet, result.factories)
		}
		if result.defenses > 0 {
			messager.planetBuiltDefenses(player, planet, result.defenses)
		}

		// message about mineral alchemy
		if result.alchemy > 0 {
			messager.planetBuiltMineralAlchemy(player, planet, result.alchemy)
		}

		// message about each terraform step
		if len(result.terraformResults) > 0 {
			for _, terraformResult := range result.terraformResults {
				messager.planetTerraform(player, planet, terraformResult.Type, terraformResult.Direction)
			}
		}

		// handle built fleets
		// TODO: Add option to merge with existing fleets at location
		for _, token := range result.tokens {
			design := token.design
			if design == nil {
				return fmt.Errorf("player %d has no design %d", player.Num, token.DesignNum)
			}
			design.Spec.NumBuilt += token.Quantity
			design.Spec.NumInstances += token.Quantity

			player.Stats.FleetsBuilt++
			player.Stats.TokensBuilt += token.Quantity

			var routeTarget *MapObject
			if planet.RouteTargetNum != None {
				routeTarget = t.game.getMapObject(planet.RouteTargetType, planet.RouteTargetNum, planet.RouteTargetPlayerNum)
			}
			fleet, err := t.buildFleet(player, planet, token.ShipToken, token.tags, routeTarget)
			if err != nil {
				return err
			}
			messager.fleetBuilt(player, planet, fleet, token.Quantity, routeTarget, token.note)
			if token.note != "" {
				// the note about what these ships are for stays with the fleet
				player.NewNotes = append(player.NewNotes, &PlayerNote{
					GameID:          player.GameID,
					PlayerNum:       player.Num,
					TargetType:      MapObjectTypeFleet,
					TargetNum:       fleet.Num,
					TargetPlayerNum: fleet.PlayerNum,
					Text:            token.note,
				})
			}
		}

		// yeet packets
		if result.packets != (Cargo{}) {
			target := t.game.getPlanet(planet.PacketTargetNum)
			packet := t.buildMineralPacket(player, planet, result.packets, target)
			messager.planetBuiltMineralPacket(player, planet, packet)
		}

		// production already put new bases on the planet, add the final one to the universe
		if len(result.starbases) > 0 {
			if err := t.addBuiltStarbases(player, planet, result.starbases, result.replacedStarbase); err != nil {
				return err
			}
			for _, starbase := range result.starbases {
				messager.planetBuiltStarbase(player, planet, starbase)
			}
		}

		// remind the player what they were building these for
		for _, note := range result.notes {
			name := ""
			if design := player.GetDesign(note.designNum); design != nil {
				name = design.Name
			}
			messager.planetBuiltNote(player, planet, note.queueItemType, name, note.numBuilt, note.note)
		}

		// planetary scanner
		if result.scanner {
			planet.Scanner = true
			messager.planetBuiltScanner(player, planet, planet.Spec.Scanner)
		}

		// genesis device, production already rerolled the planet
		if result.reset {
			messager.planetBuiltGenesisDevice(player, planet)
		}

		// re-compute spec once for brevity
		if result.scanner || result.reset {
			planet.Spec = ComputePlanetSpec(&t.game.Rules, player, planet)
		}

		// log what we actually did
		for _, itemBuilt := range result.itemsBuilt {
			if itemBuilt.numBuilt > 0 {
				t.log.Debug("built production item",
					slog.Int("Player", planet.PlayerNum),
					slog.String("Planet", planet.Name),
					slog.String("Item", string(itemBuilt.queueItemType)),
					slog.Int("DesignNum", itemBuilt.designNum),
					slog.Int("NumBuilt", itemBuilt.numBuilt),
				)
			}
		}

		// Report an empty queue, distinguishing completed work from canceled orders.
		if len(planet.ProductionQueue) == 0 {
			completed := slices.ContainsFunc(result.itemsBuilt, func(item itemBuilt) bool {
				return item.numBuilt > 0
			}) && !slices.ContainsFunc(result.itemsBuilt, func(item itemBuilt) bool {
				return item.never
			})
			messager.planetProductionQueueStatus(player, planet, completed)
		}

		// any leftover resources go back to the player for research
		player.leftoverResources += result.leftoverResources
	}
	return nil
}

// build a fleet with some number of tokens
func (t *turnGenerator) buildFleet(player *Player, planet *Planet, token ShipToken, tags Tags, routeTarget *MapObject) (*Fleet, error) {
	fleet, err := t.addFleet(player, planet.Position, token, tags)
	if err != nil {
		return nil, err
	}
	fleet.OrbitingPlanetNum = planet.Num

	fleet.Waypoints[0] = NewPlanetWaypoint(planet.Position, planet.Num, planet.Name, token.design.Spec.Engine.IdealSpeed)
	var route string
	if routeTarget != nil {
		route = routeTarget.Name
		fleet.AddWaypoint(player, WaypointDest{MO: *routeTarget}, 0, false)
		fleet.Waypoints[len(fleet.Waypoints)-1].Task = WaypointTaskRoute // follow route by default

	}

	t.log.Debug("fleet built",
		slog.Int("Player", fleet.PlayerNum),
		slog.String("Planet", planet.Name),
		slog.String("Fleet", fleet.Name),
		slog.String("Route", route),
	)
	return fleet, nil
}

// add a new fleet to the universe
func (t *turnGenerator) addFleet(player *Player, position Vector, token ShipToken, tags Tags) (*Fleet, error) {
	playerFleets := t.game.getFleetsForNumbering(player.Num)
	fleetNum := player.GetNextFleetNum(playerFleets)
	fleet := newFleetForToken(player, fleetNum, token, []Waypoint{NewPositionWaypoint(position, token.design.Spec.Engine.IdealSpeed)})
	fleet.Position = position
	fleet.Spec = ComputeFleetSpec(&t.game.Rules, player, &fleet)
	fleet.Fuel = fleet.Spec.FuelCapacity
	fleet.Spec.EstimatedRange = fleet.getEstimatedRange(player, fleet.Spec.Engine.IdealSpeed)
	fleet.Tags = tags

	t.game.Fleets = append(t.game.Fleets, &fleet)
	if err := t.game.Universe.addFleet(&fleet); err != nil {
		return nil, err
	}
	return &fleet, nil
}

// build a starbase on a planet
// build a starbase on a planet outside of production, like the starter colony base from an orbital construction module
func (t *turnGenerator) buildStarbase(player *Player, planet *Planet, design *ShipDesign) error {
	starbase := newStarbase(player, planet, design, design.Name)
	starbase.Spec = ComputeFleetSpec(&t.game.Rules, player, &starbase)
	replaced := planet.Starbase
	planet.setStarbase(&starbase)
	planet.Spec.PlanetStarbaseSpec = computePlanetStarbaseSpec(planet)
	return t.addBuiltStarbases(player, planet, []*Fleet{&starbase}, replaced)
}

// add starbases built during production to the universe. Production put each one on the planet as it
// was built, so only the last one is still there. The others were replaced later in the same year.
func (t *turnGenerator) addBuiltStarbases(player *Player, planet *Planet, starbases []*Fleet, replaced *Fleet) error {
	if replaced != nil {
		t.game.deleteStarbase(replaced)
	}

	for _, starbase := range starbases {
		player.Stats.StarbasesBuilt++
		player.Stats.TokensBuilt++
		starbase.Tokens[0].design.Spec.NumBuilt++
	}

	starbase := starbases[len(starbases)-1]
	t.log.Debug("built starbase",
		slog.Int("Player", starbase.PlayerNum),
		slog.String("Planet", planet.Name),
		slog.String("Starbase", starbase.Name),
	)
	t.game.Starbases = append(t.game.Starbases, starbase)
	return t.game.addStarbase(starbase)
}

// build a mineral packet with cargo
func (t *turnGenerator) buildMineralPacket(player *Player, planet *Planet, cargo Cargo, target *Planet) *MineralPacket {

	playerMineralPackets := t.game.getMineralPackets(player.Num)
	num := player.getNextMineralPacketNum(playerMineralPackets)
	packet := newMineralPacket(player, num, planet.PacketSpeed, planet.Spec.SafePacketSpeed, cargo, planet.Position, target.Num)
	packet.builtThisTurn = true

	t.log.Debug("mineral packet built",
		slog.Int("Player", packet.PlayerNum),
		slog.String("Planet", planet.Name),
		slog.String("Fleet", packet.Name),
	)
	t.game.MineralPackets = append(t.game.MineralPackets, packet)
	return packet
}

// Production fixes the annual research budget before population growth.
func (t *turnGenerator) getResearchBudget() map[int]int {
	budget := make(map[int]int, len(t.game.Players))
	for _, player := range t.game.Players {
		budget[player.Num] = player.leftoverResources
	}
	for _, planet := range t.game.Planets {
		if planet.Owned() {
			budget[planet.PlayerNum] += planet.Spec.ResourcesPerYearResearch
		}
	}
	return budget
}

func (t *turnGenerator) playerResearch(resourcesToSpendByPlayer map[int]int) error {
	r := newResearcher(&t.game.Rules)

	// create a map of player num to player who gained a level
	playerGainedLevel := make(map[int]bool, len(t.game.Players))

	onLevelGained := func(player *Player, field TechField) {

		messager.playerGainTechLevel(player, field, player.TechLevels.Get(field), player.Researching)
		player.updateTechsJustGained(t.game.TechStore, field)
		playerGainedLevel[player.Num] = true

		t.log.Debug("player researched new tech level",
			slog.Int("Player", player.Num),
			slog.String("Field", string(field)),
			slog.Int("Level", player.TechLevels.Get(field)),
		)
	}

	// keep track of how many research resources are stealable by other players
	stealableResearchResources := TechLevel{}

	// finally, do regular research for each player
	for _, player := range t.game.Players {
		primaryField := player.Researching
		resourcesToSpend := int(float64(resourcesToSpendByPlayer[player.Num])*player.Race.Spec.ResearchFactor + .5)
		player.ResearchSpentLastYear = resourcesToSpend

		// research tech levels until the resources run out
		spent := r.research(player, resourcesToSpend, onLevelGained)
		stealableResearchResources = stealableResearchResources.Add(spent)

		// some races research other techs in addition to their primary field
		if player.Race.Spec.ResearchSplashDamage > 0 {
			resourcesToSpendOnOtherFields := int(math.Ceil(float64(resourcesToSpendByPlayer[player.Num]) * player.Race.Spec.ResearchSplashDamage))
			for _, field := range TechFields {
				if field != primaryField {
					r.researchField(player, field, resourcesToSpendOnOtherFields, onLevelGained)
					stealableResearchResources.Set(field, stealableResearchResources.Get(field)+resourcesToSpendOnOtherFields)
					player.ResearchSpentLastYear += resourcesToSpendOnOtherFields
				}
			}
		}
	}

	livingPlayers := 0
	for _, player := range t.game.Players {
		if slices.ContainsFunc(t.game.Planets, func(p *Planet) bool { return p.PlayerNum == player.Num }) ||
			slices.ContainsFunc(t.game.Fleets, func(f *Fleet) bool { return !f.Delete && f.PlayerNum == player.Num }) {
			livingPlayers++
		}
	}
	for _, player := range t.game.Players {
		// find out if this player should steal any percentage of this research
		stealsResearch := player.Race.Spec.StealsResearch
		stolenResearch := TechLevel{
			Energy:        int(float64(stealableResearchResources.Energy) * stealsResearch.Energy),
			Weapons:       int(float64(stealableResearchResources.Weapons) * stealsResearch.Weapons),
			Propulsion:    int(float64(stealableResearchResources.Propulsion) * stealsResearch.Propulsion),
			Construction:  int(float64(stealableResearchResources.Construction) * stealsResearch.Construction),
			Electronics:   int(float64(stealableResearchResources.Electronics) * stealsResearch.Electronics),
			Biotechnology: int(float64(stealableResearchResources.Biotechnology) * stealsResearch.Biotechnology),
		}

		// we have stolen research! yay!
		// we steal the average of each research
		if stolenResearch.Total() > 0 {
			for _, field := range TechFields {
				stolenResourcesForField := stolenResearch.Get(field) / max(1, livingPlayers)
				r.researchField(player, field, stolenResourcesForField, onLevelGained)
			}
		}
	}

	// update player and design specs for players who gained a level
	for _, player := range t.game.Players {
		if !playerGainedLevel[player.Num] {
			continue
		}

		// update player spec for players who gained a level
		player.Spec = ComputePlayerSpec(player, &t.game.Rules)

		// update design spec
		for i := range player.Designs {
			var err error
			design := player.Designs[i]

			// store the numBuilt/numInstances because the spec resets them to 0
			numBuilt := design.Spec.NumBuilt
			numInstances := design.Spec.NumInstances
			design.Spec, err = ComputeShipDesignSpec(&t.game.Rules, player.TechLevels, player.Race.Spec, design)
			if err != nil {
				return fmt.Errorf("ComputeShipDesignSpec returned error: %w", err)
			}
			design.Spec.NumBuilt = numBuilt
			design.Spec.NumInstances = numInstances
		}
	}

	// update planet specs for players who gained a level
	for _, planet := range t.game.Planets {
		if !playerGainedLevel[planet.PlayerNum] {
			continue
		}
		planet.Spec = ComputePlanetSpec(&t.game.Rules, t.game.Players[planet.PlayerNum-1], planet)
	}

	// update fleet specs for players who gained a level
	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		if !playerGainedLevel[fleet.PlayerNum] {
			continue
		}
		fleet.Spec = ComputeFleetSpec(&t.game.Rules, t.game.Players[fleet.PlayerNum-1], fleet)
	}
	return nil
}

// for each planet, randomly check if the owner permaforms it
func (t *turnGenerator) permaform() {

	for _, planet := range t.game.Planets {
		if planet.Owned() {
			player := t.game.Players[planet.PlayerNum-1]
			if player.Race.Spec.PermaformChance == 0 || player.Race.Spec.PermaformPopulation == 0 {
				continue
			}
			adjustedPermaformChance := player.Race.Spec.PermaformChance
			if planet.GetPopulation() <= player.Race.Spec.PermaformPopulation {
				adjustedPermaformChance *= float64(planet.GetPopulation()) / float64(player.Race.Spec.PermaformPopulation)
			}

			if adjustedPermaformChance > t.game.Rules.random.Float64() {
				habType := HabTypes[t.game.Rules.random.Intn(len(HabTypes))]
				if player.Race.IsImmune(habType) {
					continue
				}
				direction := 0
				if center := player.Race.HabCenter().Get(habType); center > planet.BaseHab.Get(habType) {
					direction = 1
				} else if center < planet.BaseHab.Get(habType) {
					direction = -1
				}
				result := TerraformResult{Type: habType, Direction: direction}
				planet.BaseHab.Set(habType, planet.BaseHab.Get(habType)+direction)
				planet.TerraformedAmount = planet.Hab.Subtract(planet.BaseHab)

				if result.Terraformed() {
					planet.Spec = ComputePlanetSpec(&t.game.Rules, player, planet)
					planet.MarkDirty()
					messager.planetPermaform(player, planet, result.Type, result.Direction)

					t.log.Debug("player permaformed planet",
						slog.Int("Player", player.Num),
						slog.Int("Planet", planet.Num),
						slog.String("HabType", result.Type.String()),
					)
				}
			}
		}
	}

}

// grow all owned planets by some population
func (t *turnGenerator) planetGrow() {
	for _, planet := range t.game.Planets {
		if !planet.Owned() {
			// can't grow what doesn't exist
			continue
		}
		player := t.game.getPlayer(planet.PlayerNum)
		planet.Spec = ComputePlanetSpec(&t.game.Rules, player, planet)
		prevPop := planet.exactPopulation()
		planet.grow(player)

		// tell players about dying colonists
		if planet.Spec.GrowthAmount < 0 {
			if player.Race.GetPlanetHabitability(planet.Hab) < 0 {
				// negative hab pop loss takes priority over overcrowding deaths, so the messages should too
				messager.planetPopulationDecreased(player, planet, prevPop, planet.GetPopulation())
			} else {
				messager.planetPopulationDecreasedOvercrowding(player, planet, planet.Spec.GrowthAmount)
			}
		}

		t.log.Debug("planet grew",
			slog.Int("Player", planet.PlayerNum),
			slog.String("Planet", planet.Name),
			slog.Int("Capacity", int(planet.Spec.PopulationDensity*100)),
			slog.Int("PrevPopulation", prevPop),
			slog.Int("GrowthAmount", planet.Spec.GrowthAmount),
			slog.Int("Population", planet.exactPopulation()),
		)
		if planet.GetPopulation() <= 0 { // should never happen, but covers our bases
			// the starbase goes with the colony
			if planet.Starbase != nil {
				t.game.deleteStarbase(planet.Starbase)
			}
			planet.emptyPlanet()
			messager.planetDiedOff(player, planet)

			t.log.Warn("planet pop died off after growth",
				slog.Int("Player", player.Num),
				slog.String("Planet", planet.Name),
			)
		}
	}
}

// refuel fleets if they are orbiting a planet with a friendly starbase
func (t *turnGenerator) fleetRefuel() {
	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		if fleet.Fuel == fleet.Spec.FuelCapacity {
			continue
		}

		player := t.game.getPlayer(fleet.PlayerNum)

		if fleet.Spec.FuelGeneration > 0 {
			fleet.Fuel = Clamp(fleet.Fuel+fleet.Spec.FuelGeneration, 0, fleet.Spec.FuelCapacity)
			fleet.Spec.EstimatedRange = fleet.getEstimatedRange(player, fleet.Spec.Engine.IdealSpeed)
			t.log.Debug("fleet generated fuel",
				slog.Int("Player", fleet.PlayerNum),
				slog.String("Fleet", fleet.Name),
			)
		}

		planet := t.game.getOrbitingPlanet(fleet)
		if planet == nil {
			continue
		}

		// can only refuel on docks
		if planet.Spec.DockCapacity == 0 {
			continue
		}

		planetPlayer := t.game.getPlayer(planet.PlayerNum)
		if planetPlayer.IsFriend(fleet.PlayerNum) {
			fleet.Fuel = fleet.Spec.FuelCapacity
			fleet.Spec.EstimatedRange = fleet.getEstimatedRange(player, fleet.Spec.Engine.IdealSpeed)

			t.log.Debug("fleet refueled at starbase",
				slog.Int("Player", fleet.PlayerNum),
				slog.String("Planet", planet.Name),
				slog.Int("PlanetPlayer", planet.PlayerNum),
				slog.String("Fleet", fleet.Name),
			)
		}

	}
}

// strike a random planet with a comet
func (t *turnGenerator) randomCometStrike() {
	if t.game.Year < t.game.Rules.StartingYear+t.game.Rules.RandomCometMinYear {
		// no comets in the first 10 years
		return
	}

	random := t.game.Rules.random
	chance := t.game.Rules.RandomEventChances[RandomEventComet]
	if chance == 0 || t.game.Rules.random.Float64() > chance {
		// no strike today
		return
	}

	planet := t.game.Planets[random.Intn(len(t.game.Planets))]
	if planet.Owned() && t.game.Year < t.game.Rules.StartingYear+t.game.Rules.RandomCometMinYearPlayerWorld {
		// don't hit a player world in the first 20 years
		return
	}

	// pick a random sizeIndex
	sizeIndex := random.Intn(len(CometSizes))
	size := CometSizes[sizeIndex]
	stats := t.game.Rules.CometStatsBySize[size]

	// we made it, time to tear it up
	var minerals [3]int
	var mineralConcentration [3]int
	var terraformAmount [3]int

	for i := range 3 {
		// every mineral gets a slight boost
		minerals[i] = (stats.AllMinerals + random.Intn(stats.AllRandomMinerals))

		// add a bonus to some other minerals, 1 to 3 of them depending on comet size
		if i < stats.BonusAffectsMinerals {
			minerals[i] += (stats.BonusMinerals + random.Intn(stats.BonusRandomMinerals))
			mineralConcentration[i] = stats.BonusMinConcentration + random.Intn(stats.BonusRandomConcentration)
		}
		// drop down the random numbers a bit
		minerals[i] = minerals[i] >> 4

		if i < stats.AffectsHabs {
			// terraform up or down randomly
			terraformFactor := t.game.Rules.random.Intn(2)*2 - 1
			terraformAmount[i] = (stats.MinTerraform + random.Intn(stats.RandomTerraform)) * terraformFactor
		}
	}

	// shuffle the amounts so comets don't always hit the same things
	random.Shuffle(len(minerals), func(i, j int) {
		minerals[i], minerals[j] = minerals[j], minerals[i]
		mineralConcentration[i], mineralConcentration[j] = mineralConcentration[j], mineralConcentration[i]
	})
	random.Shuffle(len(terraformAmount), func(i, j int) {
		terraformAmount[i], terraformAmount[j] = terraformAmount[j], terraformAmount[i]
	})

	mineralsAdded := Mineral{minerals[0], minerals[1], minerals[2]}
	mineralConcentrationIncreased := Mineral{mineralConcentration[0], mineralConcentration[1], mineralConcentration[2]}
	habChanged := Hab{terraformAmount[0], terraformAmount[1], terraformAmount[2]}
	colonistsKilled := 0

	planet.Cargo = planet.Cargo.AddMineral(mineralsAdded)
	planet.MineralConcentration = planet.MineralConcentration.Add(mineralConcentrationIncreased).Clamp(t.game.Rules.MinMineralConcentration, t.game.Rules.MaxMineralConcentration)
	planet.Hab = planet.Hab.Add(habChanged).Clamp(t.game.Rules.MinHab, t.game.Rules.MaxHab)
	planet.BaseHab = planet.BaseHab.Add(habChanged).Clamp(t.game.Rules.MinHab, t.game.Rules.MaxHab)

	// kill planet bound colonists
	player := t.game.getPlayer(planet.PlayerNum)
	if player != nil && !player.Race.Spec.LivesOnStarbases && planet.Cargo.Colonists > 0 {
		pop := planet.GetPopulation()
		planet.Cargo.Colonists = int(float64(planet.Cargo.Colonists) * (1 - stats.PopKilledPercent))
		colonistsKilled = pop - planet.GetPopulation()
	}
	planet.MarkDirty()

	for _, player := range t.game.Players {
		messager.planetComet(player, planet, size, mineralsAdded, mineralConcentrationIncreased, habChanged, colonistsKilled)
	}

	t.log.Debug("planet struck by comet",
		slog.String("Planet", planet.Name),
		slog.Int("Player", planet.PlayerNum),
		slog.String("Size", string(size)),
		slog.String("MineralsAdded", fmt.Sprintf("%+v", mineralsAdded)),
		slog.String("MineralConcentrationIncreased", fmt.Sprintf("%+v", mineralConcentrationIncreased)),
		slog.String("HabChanged", fmt.Sprintf("%+v", habChanged)),
		slog.Int("ColonistsKilled", colonistsKilled),
	)
}

// surveyors discover a deposit of minerals on a random planet, increasing its mineral concentration
func (t *turnGenerator) randomMineralDeposit() {
	rules := &t.game.Rules
	if !t.game.RandomEvents || t.game.Year < rules.StartingYear+rules.RandomMineralDepositMinYear {
		return
	}

	random := rules.random
	chance := rules.RandomMineralDepositChanceForSize[t.game.Size]
	if chance == 0 || random.Float64() > chance || len(t.game.Planets) == 0 {
		// no deposit this year
		return
	}

	planet := t.game.Planets[random.Intn(len(t.game.Planets))]
	mineralType := MineralTypes[random.Intn(len(MineralTypes))]

	// already concentrated minerals don't get any richer, but the surveyors still report the deposit
	amount := 0
	if planet.MineralConcentration.GetAmount(mineralType) < rules.RandomMineralDepositMaxConcentration {
		bonusRange := rules.RandomMineralDepositBonusRange
		amount = random.Intn(bonusRange[1]-bonusRange[0]) + bonusRange[0]
		planet.MineralConcentration = planet.MineralConcentration.AddNum(mineralType, amount).Clamp(rules.MinMineralConcentration, rules.MaxMineralConcentration)
		planet.MarkDirty()
	}

	if player := t.game.getPlayer(planet.PlayerNum); player != nil {
		messager.planetRandomMineralDeposit(player, planet, mineralType, amount)
	}

	t.log.Debug("planet had a random mineral deposit",
		slog.String("Planet", planet.Name),
		slog.Int("Player", planet.PlayerNum),
		slog.String("Mineral", mineralType.String()),
		slog.Int("ConcentrationIncreased", amount),
	)
}

// randomPlanetaryChange has a small chance each year of permanently shifting one
// habitat axis on a random planet, cancelling its non-auto production. Colonies over
// 5,000 colonists are protected for the first 20 years.
func (t *turnGenerator) randomPlanetaryChange() {
	rules := &t.game.Rules

	// at most one planet changes per year, and only if the event's chance roll succeeds
	if !t.game.RandomEvents || len(t.game.Planets) == 0 || rules.random.Float64() >= rules.RandomEventChances[RandomEventPlanetaryChange] {
		return
	}

	// pick any planet, owned or not. Established colonies are safe for the first 20 years
	planet := t.game.Planets[rules.random.Intn(len(t.game.Planets))]
	if planet.Owned() && planet.GetPopulation() > 5000 && t.game.YearsPassed() < 20 {
		return
	}

	// pick a random hab axis and shift it 4 to 8 points, up or down. The first
	// roll is 3-5, and a 3 is rerolled into 6-8
	habType := HabTypes[rules.random.Intn(len(HabTypes))]
	amount := rules.random.Intn(3) + 3
	if amount == 3 {
		amount += rules.random.Intn(3) + 3
	}
	if rules.random.Intn(2) != 0 {
		amount = -amount
	}

	// the change is permanent, so both the current and base hab move. Each is
	// clamped separately, so the terraformed amount is recalculated
	previous := planet.Hab.Get(habType)
	planet.Hab.Set(habType, Clamp(previous+amount, rules.MinHab, rules.MaxHab))
	planet.BaseHab.Set(habType, Clamp(planet.BaseHab.Get(habType)+amount, rules.MinHab, rules.MaxHab))
	planet.TerraformedAmount = planet.Hab.Subtract(planet.BaseHab)

	// the upheaval cancels any production that wasn't an auto build
	planet.ProductionQueue = slices.DeleteFunc(planet.ProductionQueue, func(item ProductionQueueItem) bool { return !item.Type.IsAuto() })
	planet.MarkDirty()
	t.log.Debug("random planetary change",
		slog.String("Planet", planet.Name),
		slog.Int("Player", planet.PlayerNum),
		slog.String("HabType", habType.String()),
		slog.Int("Change", planet.Hab.Get(habType)-previous),
	)

	// only the owner, if there is one, is told about the change
	if player := t.game.getPlayer(planet.PlayerNum); player != nil {
		planet.Spec = ComputePlanetSpec(rules, player, planet)
		messager.planetClimateChange(player, planet, habType, planet.Hab.Get(habType)-previous)
	}
}

func (t *turnGenerator) fleetBattle() {
	battleNum := 1

	// battles share the random number generator, so resolve them in a stable order
	positions := maps.Keys(t.game.mapObjectsByPosition)
	slices.SortFunc(positions, func(a, b Vector) int {
		return cmp.Or(cmp.Compare(a.X, b.X), cmp.Compare(a.Y, b.Y))
	})
	for _, position := range positions {
		mos := t.game.mapObjectsByPosition[position]
		playersAtPosition := map[int]*Player{}
		fleets := make([]*Fleet, 0, len(mos))
		var planet *Planet

		// add all starbases and fleets at this location
		for _, mo := range mos {
			if fleet, ok := mo.(*Fleet); ok && !fleet.Delete {
				fleets = append(fleets, fleet)
				playersAtPosition[fleet.PlayerNum] = t.game.getPlayer(fleet.PlayerNum)
			} else if p, ok := mo.(*Planet); ok {
				planet = p
			}
		}

		if len(playersAtPosition) <= 1 {
			// not more than one player, no battle
			continue
		}

		battler := newBattler(t.log, &t.game.Rules, battleNum, playersAtPosition, fleets, planet)

		if battler.hasHostility() {
			// someone wants to fight, run the battle!
			record := battler.runBattle()
			fleetsAtPosition := fleets
			fleets = record.fleets

			// first discover each other and the planet
			playerNums := maps.Keys(playersAtPosition)
			slices.Sort(playerNums)
			for _, playerNum := range playerNums {
				player := playersAtPosition[playerNum]

				// discover other players at the battle
				for _, otherplayer := range playersAtPosition {
					player.discoverer.discoverPlayer(otherplayer)
				}

				// discover parts of this planet's starbase
				if planet != nil {
					player.discoverer.discoverPlanet(&t.game.Rules, planet, false, false)
				}

			}

			var highestTechLevel TechLevel
			tokens := make([]ShipToken, len(record.DestroyedTokens)) // needed for component trading function call
			salvageOwner := 1
			for i, token := range record.DestroyedTokens {
				// TODO: who owns this salvage if there are destroyed ships from different players?
				salvageOwner = token.PlayerNum

				// record its tech level for tech trading
				highestTechLevel = highestTechLevel.Max(token.design.Spec.TechLevel)
				tokens[i].DesignNum = token.DesignNum
				tokens[i].Quantity = token.Quantity
				tokens[i].design = token.design
			}

			salvageMinerals := record.salvageMinerals

			// every player should discover all designs in a battle as if they were penscanned.
			designsToDiscover := map[playerObject]*ShipDesign{}
			fleetsToDiscover := map[playerObject]*Fleet{}
			survivingPlayers := make(map[int]bool, len(playersAtPosition))
			for _, fleet := range fleets {
				updatedTokens := make([]ShipToken, 0, len(fleet.Tokens))
				for _, token := range fleet.Tokens {
					// add this design to our set of designs that should be discovered
					designsToDiscover[playerObjectKey(fleet.PlayerNum, token.DesignNum)] = token.design
					if token.Quantity > 0 {
						// keep this token
						updatedTokens = append(updatedTokens, token)
					}
				}
				fleet.Tokens = updatedTokens

				if len(fleet.Tokens) == 0 {
					// dead fleet, remove it
					if fleet.Starbase {
						// AR races live on starbases, so empty the planet
						player := t.game.getPlayer(fleet.PlayerNum)
						if player.Race.Spec.LivesOnStarbases {
							planet.emptyPlanet()
							messager.planetDiedOff(player, planet)
						}
						// remove this starbase from the planet
						t.game.deleteStarbase(fleet)
						planet.Starbase = nil
						planet.Spec.PlanetStarbaseSpec = computePlanetStarbaseSpec(planet)
					} else {
						t.game.deleteFleet(fleet)
					}

					// for any fleets targeting this dead fleet, update their target to the planet (or none)
					for _, otherFleet := range fleetsAtPosition {
						wp0 := &otherFleet.Waypoints[0]
						if wp0.TargetPlayerNum == fleet.PlayerNum && wp0.TargetNum == fleet.Num {
							wp0.clearTarget()
							if planet != nil {
								wp0.targetPlanet(planet)
							}
						}
					}
				} else {
					// this player survived
					survivingPlayers[fleet.PlayerNum] = true
					// every player discovers the remaining fleets after a battle
					fleetsToDiscover[playerObjectKey(fleet.PlayerNum, fleet.Num)] = fleet
				}

				// recompute the spec of this fleet and make sure we don't have extra fuel sitting around
				fleet.Spec = ComputeFleetSpec(&t.game.Rules, t.game.getPlayer(fleet.PlayerNum), fleet)
				fleet.reduceFuelToMax()

				// jettison cargo
				jettisoned := fleet.reduceCargoToMax()
				record.Stats.CargoLostByPlayer[fleet.PlayerNum] = record.Stats.CargoLostByPlayer[fleet.PlayerNum].Add(jettisoned)
				jettisonedMinerals := jettisoned.ToMineral()
				if jettisonedMinerals.Total() > 0 {
					salvageMinerals = salvageMinerals.Add(jettisonedMinerals)
				}
			}

			// discover all alien designs
			for _, design := range designsToDiscover {
				for _, player := range playersAtPosition {
					if player.Num != design.PlayerNum {
						player.discoverer.discoverDesign(design, true)
					}
				}
			}

			for _, fleet := range fleetsToDiscover {
				// all players discover each remaining fleet in the battle
				for _, player := range playersAtPosition {
					if fleet.PlayerNum == player.Num || fleet.Starbase {
						continue
					}
					player.discoverer.discoverFleet(fleet, false)
				}
			}

			// each player should discover starbase info after battle, including a starbase that was destroyed
			if planet != nil {
				for _, player := range playersAtPosition {
					if planet.PlayerNum == player.Num {
						continue
					}
					player.discoverer.discoverPlanetStarbase(planet)
				}
			}

			salvageMinerals = salvageMinerals.Add(record.dumpedMinerals)
			if salvageMinerals.Total() > 0 {
				if planet == nil {
					t.game.getOrCreateSalvage(record.Position, salvageOwner, salvageMinerals.ToCargo())
				} else {
					planet.Cargo = planet.Cargo.AddMineral(salvageMinerals)
				}
			}

			// message each player
			sharedWith := map[int]bool{}
			for _, player := range playersAtPosition {
				// player knows about the battle
				player.BattleRecords = append(player.BattleRecords, *record)
				messager.battle(player, planet, record)

				// share battle records with allies
				for _, otherPlayer := range t.game.Players {
					if _, ok := playersAtPosition[otherPlayer.Num]; ok {
						// player is already here, no need to record the battle
						continue
					}
					if !player.IsSharingMap(otherPlayer.Num) {
						// not sharing with this player
						continue
					}
					if sharedWith[otherPlayer.Num] {
						// another ally in this battle already shared it
						continue
					}
					sharedWith[otherPlayer.Num] = true

					// share the battle recording with this player
					otherPlayer.BattleRecords = append(otherPlayer.BattleRecords, *record)
					messager.battleAlly(otherPlayer, planet, record)
				}
			}

			// check for tech trades
			tt := newTechTrader()
			survivingPlayerNums := maps.Keys(survivingPlayers)
			slices.Sort(survivingPlayerNums)
			for _, playerNum := range survivingPlayerNums {
				survived := survivingPlayers[playerNum]
				if !survived {
					continue // dead fleets tell no tales...
				}

				player := t.game.getPlayer(playerNum)
				field, acquiredPart := tt.checkFleetTechTrade(&t.game.Rules, player, tokens)
				if field != TechFieldNone {
					// we gained a level!
					player.techLevelGained = true
					grantTradeResearch(&t.game.Rules, player, field)
					messager.playerTechGainedBattle(player, planet, record, field)

					t.log.Debug("gained tech level from battle",
						slog.Int("Battle", battleNum),
						slog.Int("Player", player.Num),
						slog.String("field", string(field)),
					)
				}

				if acquiredPart != nil {
					if player.AcquiredTechs == nil {
						player.AcquiredTechs = map[string]bool{}
					}
					player.AcquiredTechs[acquiredPart.Name] = true
					player.acquirablePartGained = true
					messager.playerAcquirablePartGainedBattle(player, planet, record, acquiredPart.Name)
					t.log.Debug("gained tech part from battle",
						slog.Int("Battle", battleNum),
						slog.Int("Player", player.Num),
						slog.String("tech", acquiredPart.Name),
					)
				}
			}

			t.log.Debug("battle finished",
				slog.Int("Battle", battleNum),
				slog.String("Players", fmt.Sprintf("%v", maps.Keys(playersAtPosition))),
			)
			battleNum++
		}
	}
}

func (t *turnGenerator) fleetBomb() {
	bomber := newBomber(t.log, &t.game.Rules)
	for _, planet := range t.game.Planets {
		if !planet.Owned() || planet.GetPopulation() == 0 || planet.Spec.HasStarbase {
			// can't bomb uninhabited planets, planets with starbases
			continue
		}
		planetPlayer := t.game.getPlayer(planet.PlayerNum)
		if planetPlayer.Race.Spec.LivesOnStarbases {
			// can't bomb planets that are owned by AR races
			continue
		}

		// find any enemy bombers orbiting this planet
		enemyBombers := []*Fleet{}
		for _, mo := range t.game.getMapObjectsAtPosition(planet.Position) {
			if fleet, ok := mo.(*Fleet); ok {
				fleetPlayer := t.game.getPlayer(fleet.PlayerNum)
				willBomb := fleet.willAttack(fleetPlayer, planet.PlayerNum)
				if fleet.Delete || len(fleet.Tokens) == 0 || fleet.OwnedBy(planetPlayer.Num) {
					continue
				}
				if fleet.Spec.Bomber && willBomb {
					enemyBombers = append(enemyBombers, fleet)
				}

				// in case our planet is destroyed by this bomber, discover any fleets in orbit
				for _, token := range fleet.Tokens {
					planetPlayer.discoverer.discoverDesign(token.design, planetPlayer.Race.Spec.DiscoverDesignOnScan)
				}
				planetPlayer.discoverer.discoverFleet(fleet, false)
			}
		}

		if len(enemyBombers) > 0 {
			// see if this planet has enemy bomber fleets, and if so, bomb it
			bomber.bombPlanet(planet, planetPlayer, enemyBombers, t.game)

			if planet.PlayerNum != planetPlayer.Num {
				// the planet was lost; discover the new (lack of an) owner and reset other intel
				planetPlayer.discoverer.clearPlanetOwnerIntel(planet)
				planetPlayer.discoverer.discoverPlanet(&t.game.Rules, planet, false, false)
			}
		}
	}
}

func (t *turnGenerator) mysteryTraderMeet() error {

	for _, mt := range t.game.MysteryTraders {

		mapObjectsAtPosition := t.game.mapObjectsByPosition[mt.Position]
		if len(mapObjectsAtPosition) <= 1 {
			continue
		}

		for _, mo := range mapObjectsAtPosition {
			// every player with a fleet targeting the trader meets it, but only fleets
			// ordered to meet it are absorbed
			if fleet, ok := mo.(*Fleet); ok && !fleet.Delete && fleet.targetingMysteryTrader(mt) {

				player := t.game.getPlayer(fleet.PlayerNum)

				if mt.rewardedPlayer(player.Num) {
					// the same mystery trader can't give the same player a reward twice
					player.Messages = append(player.Messages, newMysteryTraderMessage(PlayerMessageMysteryTraderAlreadyRewarded, mt).withSpec(PlayerMessageSpec{}.withTargetFleet(fleet)))
					continue
				}

				reward := mt.meet(&t.game.Rules, t.game.Game, fleet, player)

				if reward.Type == MysteryTraderRewardNone {
					// a qualifying offer is absorbed even if a maxed player gets no reward
					if fleet.Cargo.ToMineral().Total() >= mt.RequestedBoon {
						mt.PlayersRewarded[player.Num] = true
						t.game.deleteFleet(fleet)
					}
					// report that this offer produced no reward
					player.Messages = append(player.Messages, newMysteryTraderMessage(PlayerMessageMysteryTraderMetWithoutReward, mt).withSpec(PlayerMessageSpec{}.withTargetFleet(fleet)))
					continue
				}

				// record that this mystery trader awarded this player
				mt.PlayersRewarded[player.Num] = true

				// player got a reward
				switch reward.Type {
				case MysteryTraderRewardResearch:
					// tech levels!
					// we gained a level!
					// research was granted when the trader chose the reward
					player.Messages = append(player.Messages, newMysteryTraderMessage(PlayerMessageMysteryTraderMetWithReward, mt).
						withSpec(PlayerMessageSpec{MysteryTrader: &PlayerMessageSpecMysteryTrader{reward, 0}}.
							withTargetFleet(fleet)))

					t.log.Debug("gained tech levels from mysteryTrader",
						slog.Int("MysteryTrader", mt.Num),
						slog.Int("Player", player.Num),
						slog.String("TechLevel", fmt.Sprintf("%v", reward.TechLevels)),
					)
				case MysteryTraderRewardLifeboat:
					design := player.GetDesignByName(reward.Ship.Name)
					if design != nil && !design.MysteryTrader {
						// uh oh, the player has their own design named the same as the mystery trader, they get nothing
						t.log.Debug("player had design with same name as mysteryTrader design",
							slog.Int("MysteryTrader", mt.Num),
							slog.Int("Player", player.Num),
							slog.String("Ship", reward.Ship.Name),
						)
						player.Messages = append(player.Messages, newMysteryTraderMessage(PlayerMessageMysteryTraderMetWithoutReward, mt).withSpec(PlayerMessageSpec{MysteryTrader: &PlayerMessageSpecMysteryTrader{reward, 0}}.withTargetFleet(fleet)))
						continue
					}
					if design == nil {
						// give the player a new design
						design = reward.Ship
						num := player.GetNextDesignNum(player.Designs)
						design.PlayerNum = player.Num
						design.Num = num
						design.GameDBObject = GameDBObject{}

						var err error
						design.Spec, err = ComputeShipDesignSpec(&t.game.Rules, player.TechLevels, player.Race.Spec, design)
						if err != nil {
							return fmt.Errorf("ComputeShipDesignSpec returned error: %w", err)
						}
						player.Designs = append(player.Designs, design)
						t.game.addDesign(design)
					}
					token := ShipToken{design: design, DesignNum: design.Num, Quantity: reward.ShipCount}
					design.Spec.NumInstances += token.Quantity
					design.Spec.NumBuilt += token.Quantity
					// make this design owned by another player
					design.OriginalPlayerNum = len(t.game.Players) + 1

					rewardFleet, err := t.addFleet(player, fleet.Position, token, Tags{})
					if err != nil {
						return err
					}

					player.Messages = append(player.Messages, newMysteryTraderMessage(PlayerMessageMysteryTraderMetWithReward, mt).withSpec(PlayerMessageSpec{MysteryTrader: &PlayerMessageSpecMysteryTrader{reward, rewardFleet.Num}}.withTargetFleet(fleet)))

					t.log.Debug("new fleet created from mysteryTrader reward",
						slog.Int("Player", rewardFleet.PlayerNum),
						slog.String("Position", rewardFleet.Position.String()),
						slog.String("Fleet", rewardFleet.Name),
						slog.Int("ShipCount", reward.ShipCount),
					)
				default:
					// MT awarded tech
					mtTech := t.game.GetTech(reward.Tech)
					if mtTech == nil {
						return fmt.Errorf("mystery trader %d awarded unknown tech %s", mt.Num, reward.Tech)
					}
					if _, ok := player.AcquiredTechs[reward.Tech]; ok {
						t.log.Warn("player already has tech awarded by mysteryTrader",
							slog.Int("MysteryTrader", mt.Num),
							slog.Int("Player", player.Num),
							slog.String("Tech", reward.Tech),
						)
					}
					if player.AcquiredTechs == nil {
						player.AcquiredTechs = map[string]bool{}
					}
					player.AcquiredTechs[reward.Tech] = true
					player.Messages = append(player.Messages, newMysteryTraderMessage(PlayerMessageMysteryTraderMetWithReward, mt).withSpec(PlayerMessageSpec{MysteryTrader: &PlayerMessageSpecMysteryTrader{reward, 0}}.withTargetFleet(fleet)))
				}

				// remove the absorbed fleet from the universe
				t.game.deleteFleet(fleet)
			}
		}
	}
	return nil
}

// decay Minefields and remove any minefields that are too small
func (t *turnGenerator) decayMines() {
	for _, minefield := range t.game.Minefields {
		player := t.game.getPlayer(minefield.PlayerNum)
		decayRate := minefield.getDecayRate(&t.game.Rules, player, NumMapObjectsWithin(t.game.Planets, minefield.Position, minefield.Radius()))
		minefield.NumMines -= decayRate
		if minefield.NumMines <= 10 {
			t.game.deleteMinefield(minefield)
			continue
		}

		t.log.Debug("decayed minefield",
			slog.Int("Player", minefield.PlayerNum),
			slog.String("Minefield", minefield.Name),
			slog.Int("NumMines", minefield.NumMines),
		)
	}
}

func (t *turnGenerator) fleetLayMines() {
	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		wp0 := fleet.Waypoints[0]
		if wp0.Task == WaypointTaskLayMinefield {
			player := t.game.getPlayer(fleet.PlayerNum)

			if !fleet.Spec.CanLayMines {
				messager.fleetMinesLaidFailed(player, fleet)
				continue
			}

			for mineType, minesLaid := range fleet.Spec.MineLayingRateByMineType {
				if len(fleet.Waypoints) > 1 {
					minesLaid = int(float64(minesLaid) * player.Race.Spec.MinefieldRateMoveFactor)
				}

				// We aren't laying mines (probably because we're moving, skip it)
				if minesLaid == 0 {
					continue
				}

				// See if we are adding to an existing minefield
				minefield := t.game.getMinefieldNearPosition(player.Num, fleet.Position, mineType)
				if minefield == nil {
					minefield = newMinefield(player, mineType, minesLaid, t.game.getNextMinefieldNum(), fleet.Position)
					t.game.addMinefield(minefield)
				} else {
					// Add to it!
					minefield.NumMines += minesLaid
				}

				messager.fleetMinesLaid(player, fleet, minefield, minesLaid)

				if minefield.Position != fleet.Position {
					// Move this minefield closer to us (in case it's not in our location)
					// This was taken from the FreeStars codebase (like many other things)
					minefield.moveTowardsMineLayer(fleet.Position, minesLaid)
				}

				t.log.Debug("laid mines",
					slog.Int("Player", fleet.PlayerNum),
					slog.String("Fleet", fleet.Name),
					slog.Int("MinesLaid", minesLaid),
					slog.String("Minefield", minefield.Name),
					slog.Int("NumMines", minefield.NumMines),
				)
			}
		}
	}

}

// process transfer fleet orders to gift fleets to other players
func (t *turnGenerator) fleetTransferOwner() {
	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		wp0 := &fleet.Waypoints[0]
		if wp0.Task == WaypointTaskTransferFleet {
			player := t.game.getPlayer(fleet.PlayerNum)
			targetPlayer := t.game.getPlayer(wp0.TransferToPlayer)

			if targetPlayer == nil {
				// can't find target player
				messager.fleetTransferInvalidPlayer(player, fleet)
				t.log.Error("tried to transfer fleet but target player doesn't exist",
					slog.Int("Player", fleet.PlayerNum),
					slog.String("Fleet", fleet.Name),
					slog.Int("TargetPlayer", wp0.TargetPlayerNum),
				)
				wp0.Task = WaypointTaskNone
				wp0.TransferToPlayer = None
				continue
			}

			if fleet.Cargo.Colonists > 0 {
				// can't give colonists
				messager.fleetTransferInvalidColonists(player, fleet, targetPlayer)
				t.log.Debug("transferring fleet failed, fleet has colonists",
					slog.Int("Player", fleet.PlayerNum),
					slog.String("Fleet", fleet.Name),
				)
				wp0.Task = WaypointTaskNone
				wp0.TransferToPlayer = None
				continue
			}

			if targetPlayer == player {
				t.log.Error("tried to transfer fleet to self",
					slog.Int("Player", fleet.PlayerNum),
					slog.String("Fleet", fleet.Name),
				)
				wp0.Task = WaypointTaskNone
				wp0.TransferToPlayer = None
				continue
			}

			if !targetPlayer.IsFriend(player.Num) {
				// they are not allies, they will refuse the offer
				messager.fleetTransferInvalidGiveRefused(player, fleet, targetPlayer)
				messager.fleetTransferInvalidReceiveRefused(targetPlayer, fleet, player)
				t.log.Debug("transferring fleet refused",
					slog.Int("Player", fleet.PlayerNum),
					slog.String("Fleet", fleet.Name),
					slog.Int("TargetPlayer", targetPlayer.Num),
				)
				wp0.Task = WaypointTaskNone
				wp0.TransferToPlayer = None

				continue
			}

			// give the gift of this fleet!
			t.log.Debug("transferring fleet",
				slog.Int("Player", fleet.PlayerNum),
				slog.String("Fleet", fleet.Name),
				slog.Int("TargetPlayer", targetPlayer.Num),
			)
			for i := range fleet.Tokens {
				token := &fleet.Tokens[i]
				design := token.design

				// ships going back to the player who designed them use that player's own design again, if they still have it
				var targetPlayerDesign *ShipDesign
				if design.OriginalPlayerNum == targetPlayer.Num {
					for _, original := range targetPlayer.Designs {
						if original.OriginalPlayerNum == None && original.Hull == design.Hull && original.SlotsEqual(design.Slots) {
							targetPlayerDesign = original
							break
						}
					}
				}

				if targetPlayerDesign == nil {
					// give the player a copy of this design
					newName := fmt.Sprintf("%s %s", player.Race.PluralName, design.Name)
					targetPlayerDesign = targetPlayer.GetDesignByName(newName)
					if targetPlayerDesign == nil || !targetPlayerDesign.SlotsEqual(design.Slots) {
						// a new design for the target player
						newDesign := *design
						newDesign.GameDBObject = GameDBObject{}
						newDesign.Name = newName
						// the description is the designer's private note
						newDesign.Description = ""
						newDesign.OriginalPlayerNum = player.Num
						newDesign.PlayerNum = targetPlayer.Num
						newDesign.Num = targetPlayer.GetNextDesignNum(targetPlayer.Designs)
						if targetPlayerDesign != nil {
							// uh oh, design has been updated since the last time it was transferred to us...
							// rev the version and append it to the name
							newDesign.Version++
							newDesign.Name = fmt.Sprintf("%s v%d", newName, newDesign.Version)
						}
						// the new owner hasn't built or been given any of these yet
						newDesign.Spec.NumBuilt = 0
						newDesign.Spec.NumInstances = 0
						targetPlayerDesign = &newDesign
						targetPlayer.Designs = append(targetPlayer.Designs, targetPlayerDesign)
						t.game.addDesign(targetPlayerDesign)
					}

					// ships we were given count as built, so the design shows how many we have of how many we got
					targetPlayerDesign.Spec.NumBuilt += token.Quantity
				}

				// the instance counts are redone for every design at the end of the turn
				token.design = targetPlayerDesign
				token.DesignNum = targetPlayerDesign.Num
			}

			playerFleets := t.game.getFleetsForNumbering(targetPlayer.Num)
			fleet.Num = targetPlayer.GetNextFleetNum(playerFleets)
			fleet.PlayerNum = targetPlayer.Num

			// clear out the waypoints
			wp0.Task = WaypointTaskNone
			wp0.TransferToPlayer = None
			fleet.Waypoints = fleet.Waypoints[:1]

			// notify the player here (before we give it away and change the name)
			messager.fleetTransferGiven(player, fleet, targetPlayer)
			messager.fleetTransferReceived(targetPlayer, fleet, player)

			fleet.Rename(fmt.Sprintf("%s %s", player.Race.PluralName, fleet.BaseName))

		}
	}
}

func (t *turnGenerator) instaform() {
	for _, planet := range t.game.Planets {
		if planet.Owned() {
			player := t.game.getPlayer(planet.PlayerNum)
			if player.Race.Spec.Instaforming {
				// find out how much our instaform would terraform this planet from base
				terraformer := NewTerraformer()
				instaformAmount := terraformer.GetTerraformAmount(planet.BaseHab, planet.BaseHab, player, player)
				newHab := planet.BaseHab.Add(instaformAmount)

				// see if we would change this planet's hab
				if newHab != planet.Hab {
					// Instantly terraform this planet (but don't update planet.TerraformAmount, this change doesn't stick if we leave)
					prevHab := planet.Hab
					planet.Hab = newHab
					planet.Spec = ComputePlanetSpec(&t.game.Rules, player, planet)
					messager.planetInstaform(player, planet, instaformAmount)

					t.log.Debug("instaformed planet",
						slog.Int("Player", player.Num),
						slog.String("Planet", planet.Name),
						slog.String("PreviousHab", prevHab.String()),
						slog.String("Hab", planet.Hab.String()),
					)
				}
			}
		}
	}
}

func (t *turnGenerator) fleetSweepMines() {

	// fleets and starbases sweep
	for _, fleet := range append(t.game.Fleets, t.game.Starbases...) {
		if !fleet.Delete && fleet.Spec.MineSweep > 0 {
			fleetPlayer := t.game.getPlayer(fleet.PlayerNum)
			for _, minefield := range t.game.Minefields {
				// don't sweep dead fields
				if minefield.Delete {
					continue
				}

				// sweep mines
				if fleet.willAttack(fleetPlayer, minefield.PlayerNum) && isPointInCircle(fleet.Position, minefield.Position, minefield.Radius()) {
					minefieldPlayer := t.game.getPlayer(minefield.PlayerNum)
					numSwept := minefield.sweep(&t.game.Rules, fleet.Position, fleet.Spec.MineSweep)

					if numSwept == 0 {
						t.log.Debug("no mines swept",
							slog.Int("Player", fleet.PlayerNum),
							slog.String("Fleet", fleet.Name),
							slog.String("Minefield", minefield.Name),
							slog.Int("MinefieldPlayer", minefield.PlayerNum),
							slog.Int("NumMines", minefield.NumMines),
						)
						continue
					}

					messager.fleetMinefieldSwept(fleetPlayer, fleet, minefield, numSwept)
					messager.fleetMinefieldSwept(minefieldPlayer, fleet, minefield, numSwept)

					t.log.Debug("fleet swept mines",
						slog.Int("Player", fleet.PlayerNum),
						slog.String("Fleet", fleet.Name),
						slog.String("Minefield", minefield.Name),
						slog.Int("MinefieldPlayer", minefield.PlayerNum),
						slog.Int("NumMines", minefield.NumMines),
					)
					if minefield.NumMines <= 10 {
						t.game.deleteMinefield(minefield)
						continue
					}
				}
			}
		}
	}

}

// repair fleets and starbases
func (t *turnGenerator) fleetRepair() {
	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		player := t.game.getPlayer(fleet.PlayerNum)
		orbiting := t.game.getOrbitingPlanet(fleet)
		fleet.repairFleet(t.log, &t.game.Rules, player, orbiting)
	}

	for _, starbase := range t.game.Starbases {
		if starbase.Delete {
			continue
		}

		if starbase.Tokens[0].QuantityDamaged == 0 {
			continue
		}

		player := t.game.getPlayer(starbase.PlayerNum)
		starbase.repairStarbase(t.log, &t.game.Rules, player)
	}
}

func (t *turnGenerator) fleetRemoteTerraform() {
	for _, fleet := range t.game.Fleets {
		if fleet.Delete {
			continue
		}

		// can't remote terraform with this fleet
		if fleet.Spec.TerraformRate == 0 {
			continue
		}

		// not over a planet
		if fleet.OrbitingPlanetNum == None {
			continue
		}

		// Remote terraforming requires an occupied planet; our own planets qualify.
		planet := t.game.getPlanet(fleet.OrbitingPlanetNum)
		if !planet.Owned() {
			continue
		}

		player := t.game.getPlayer(fleet.PlayerNum)
		planetPlayer := t.game.getPlayer(planet.PlayerNum)
		deterraform := fleet.willAttack(player, planet.PlayerNum)
		friend := player.IsFriend(planet.PlayerNum)

		// A hostile starbase protects the planet from orbital adjusters.
		if !friend && (!deterraform || planet.Spec.HasStarbase) {
			continue
		}

		terraformer := NewTerraformer()
		initialHab := planet.Hab
		for i := 0; i < fleet.Spec.TerraformRate; i++ {
			result := terraformer.TerraformOneStep(planet, planetPlayer, player, deterraform)
			if result != (TerraformResult{}) {
				t.log.Debug("fleet remote terraformed planet",
					slog.Int("Player", fleet.PlayerNum),
					slog.String("Fleet", fleet.Name),
					slog.String("Planet", planet.Name),
					slog.String("HabType", result.Type.String()),
				)
			}
		}
		// Like the original remote terraforming report, summarize the fleet's
		// work using the planet owner's value before and after terraforming.
		if planet.Hab != initialHab {
			messager.planetRemoteTerraform(player, planetPlayer, planet, fleet, initialHab, deterraform)
			if planetPlayer.Num != player.Num {
				messager.planetRemoteTerraform(planetPlayer, planetPlayer, planet, fleet, initialHab, deterraform)
			}
		}
	}
}

func (t *turnGenerator) fleetPatrol(player *Player) {
	for _, fleet := range t.game.Fleets {
		if fleet.Delete || fleet.PlayerNum != player.Num {
			continue
		}

		if len(fleet.Waypoints) != 1 {
			continue
		}

		wp := &fleet.Waypoints[0]
		if wp.Task != WaypointTaskPatrol {
			continue
		}

		rangeDistanceSquared := wp.PatrolRange * wp.PatrolRange
		if wp.PatrolRange == PatrolRangeInfinite {
			rangeDistanceSquared = math.MaxInt
		}

		closestDistance := math.MaxInt
		var closest *Fleet

		for _, enemyFleet := range player.FleetIntels {
			if fleet.willAttack(player, enemyFleet.PlayerNum) {
				distSquaredToFleet := fleet.Position.DistanceSquaredTo(enemyFleet.Position)
				if distSquaredToFleet <= rangeDistanceSquared {
					if distSquaredToFleet < closestDistance {
						closestDistance = distSquaredToFleet
						closest = enemyFleet
					}
				}
			}
		}

		if closest != nil {

			if wp.PatrolWarpSpeed == PatrolWarpSpeedAutomatic {
				wp.PatrolWarpSpeed = fleet.Spec.Engine.IdealSpeed
			}

			// add a waypoint to the fleet
			wpTarget := NewFleetWaypoint(closest.Position, closest.Num, closest.PlayerNum, closest.Name, wp.PatrolWarpSpeed)
			// this is an ephemeral waypoint that isn't ever "completed" and so shouldn't be repeated. This should probably be
			// named differently...
			wpTarget.PartiallyComplete = true

			// for fleets that do Patrol + repeat orders, we let them intercept the fleet
			// and head back to base to patrol again
			// if they aren't repeating orders, we assume they just want to keep patroling
			// and auto intercepting the closest fleet they will attack. Roaming the universe
			// for all time.
			if !fleet.RepeatOrders {
				wpTarget.Task = WaypointTaskPatrol
				wpTarget.PatrolRange = wp.PatrolRange
				wpTarget.PatrolWarpSpeed = wp.PatrolWarpSpeed
				wpTarget.PartiallyComplete = false
			}

			// repeating patrols come back to patrol here again after the intercept
			base := *wp
			base.processed = false
			fleet.Waypoints = append(fleet.Waypoints, wpTarget)
			if fleet.RepeatOrders {
				fleet.Waypoints = append(fleet.Waypoints, base)
			}

			messager.fleetPatrolTargeted(player, fleet, closest)

			t.log.Debug("fleet patrol targeted enemy",
				slog.Int("Player", fleet.PlayerNum),
				slog.String("Fleet", fleet.Name),
				slog.String("Target", closest.Name),
				slog.Int("TargetPlayer", closest.PlayerNum),
			)
		}
	}
}

func (t *turnGenerator) scan() error {
	for _, player := range t.game.Players {
		player.Spec = ComputePlayerSpec(player, &t.game.Rules)

		scanner := newPlayerScanner(t.game.Universe, t.game.Players, &t.game.Rules, player)
		if err := scanner.scan(); err != nil {
			return fmt.Errorf("scan universe and update player intel failed: %w", err)
		}
		t.fleetPatrol(player)

		player.SubmittedTurn = false
	}

	// now that everyone has scanned, allies share who they know about
	sharePlayerIntel(t.game.Players)

	return nil
}

// Preserve population after production and growth for this year's scores.
func (t *turnGenerator) captureScorePopulations() {
	t.scorePopulations = make(map[*Planet]planetScorePopulation, len(t.game.Planets))
	for _, planet := range t.game.Planets {
		t.scorePopulations[planet] = planetScorePopulation{planet.PlayerNum, planet.Cargo.Colonists}
	}
}

// Here's how empires score:
// Planets:  From 1 to 6 points, scoring 1 point for each 100,000 colonists
// Starbases: 3 points each (doesn't include Orbital Forts)
// Unarmed Ships: An unarmed ship has a power rating of 0. You receive 1/2 point for each unarmed ship (up to the number of planets you own).
// Escort Ships: An escort ship has a power rating greater than 0 and less than 2000. You receive 2 points for each Escort ship (up to the number of planets you own).
// Capital Ships A Capital ship has a power rating of greater than 1999.  For each capital ship, you receive points calculated by the following formula:
// Points = (8 * #_capital_ships * #_planets) /( #_capital_ships + #_planets)
//
//	For example, if you have 20 capital ships and 30 planets, you receive (8 x 20 x 30) / (20 + 30) or 4.8 points for each ship.
//	      Tech Levels:  1 point for levels 1-3,
//	                    2 points for levels 4-6,
//	                    3 points for levels 7-9,
//	                    4 points for level 10 and above
//
// Resources: 1 point for every 30 resources

func (t *turnGenerator) calculatePlayerScore(player *Player) PlayerScore {
	score := PlayerScore{}
	for _, planet := range t.game.Planets {
		if planet.PlayerNum != player.Num {
			continue
		}
		score.Planets++
		if planet.Spec.HasStarbase && planet.Spec.DockCapacity != 0 {
			score.Starbases++
		}
		population, resources := planet.GetPopulation(), planet.Spec.ResourcesPerYear
		if saved, ok := t.scorePopulations[planet]; ok && saved.playerNum == player.Num {
			// Cargo orders after production must not lower this year's population or resource score.
			copy := *planet
			copy.Cargo.Colonists = saved.colonists
			population = copy.GetPopulation()
			resources = ComputePlanetSpec(&t.game.Rules, player, &copy).ResourcesPerYear
		}
		score.Score += min((population+99999)/100000, 6)
		score.Resources += max(0, resources)
	}
	for _, fleet := range t.game.Fleets {
		if fleet.Delete || fleet.PlayerNum != player.Num {
			continue
		}
		for _, token := range fleet.Tokens {
			switch power := token.design.Spec.PowerRating; {
			case power <= 0:
				score.UnarmedShips += token.Quantity
			case power < 2000:
				score.EscortShips += token.Quantity
			default:
				score.CapitalShips += token.Quantity
			}
		}
	}
	if score.Planets+score.UnarmedShips+score.EscortShips+score.CapitalShips > 0 {
		for _, field := range TechFields {
			level := player.TechLevels.Get(field)
			score.TechLevels += level
			switch {
			case level < 4:
				score.Score += level
			case level < 7:
				score.Score += level*2 - 3
			case level < 10:
				score.Score += level*3 - 9
			default:
				score.Score += level*4 - 18
			}
		}
	}

	// Calculate additional score components
	// Resources: 1 point for every 30 resources
	score.Score += score.Resources / 30
	// Starbases: 3 points each (doesn't include Orbital Forts)
	score.Score += score.Starbases * 3
	// Unarmed Ships: You receive 1/2 point for each unarmed ship (up to the number of planets you own).
	score.Score += min(score.UnarmedShips, score.Planets) / 2
	// Escort Ships: You receive 2 points for each Escort ship (up to the number of planets you own).
	score.Score += min(score.EscortShips, score.Planets) * 2
	// Capital Ships (8 * #_capital_ships * #_planets) /( #_capital_ships + #_planets)
	if score.CapitalShips > 0 {
		score.Score += 8 * score.CapitalShips * score.Planets / (score.CapitalShips + score.Planets)
	}
	return score
}

func (t *turnGenerator) calculateScores() {
	for _, player := range t.game.Players {
		player.ScoreHistory = append(player.ScoreHistory, t.calculatePlayerScore(player))
	}

	// sort players by score, highest to lowest
	scoreSortedPlayers := make([]*Player, len(t.game.Players))
	copy(scoreSortedPlayers, t.game.Players)
	slices.SortFunc(scoreSortedPlayers, func(p1, p2 *Player) int {
		return p2.GetScore().Score - p1.GetScore().Score
	})

	// update rank for all scores
	rank := 1
	for i, player := range scoreSortedPlayers {
		if i > 0 {
			if scoreSortedPlayers[i-1].GetScore().Score != player.GetScore().Score {
				rank = i + 1
			}
		}

		if len(player.ScoreHistory) > 0 {
			score := &player.ScoreHistory[len(player.ScoreHistory)-1]
			score.Rank = rank
		}
	}

	t.checkVictory()

	// share score intel if show public scores is enabled, or if a victor has been found
	if (t.game.PublicPlayerScores && t.game.Rules.ShowPublicScoresAfterYears > 0 && t.game.YearsPassed() >= t.game.Rules.ShowPublicScoresAfterYears) || t.game.VictorDeclared {
		// other players don't see the start of each other's score history
		hiddenYears := t.game.Rules.ShowPublicScoresAfterYears
		for _, player := range t.game.Players {
			discoverer := player.discoverer
			for _, otherPlayer := range t.game.Players {

				if player.Num == otherPlayer.Num {
					// our score is stored separately
					continue
				}
				discoverer.discoverPlayerScores(otherPlayer, hiddenYears)
			}
		}
	}
}

func (t *turnGenerator) checkBattleReports() {
	for _, player := range t.game.Players {
		if len(player.BattleRecords) == 0 {
			continue
		}
		// notify this player there are battle reports
		messager.battleReports(player)
	}

}

// Evaluate victory once all players have scores for the current year.
func (t *turnGenerator) checkVictory() {
	alreadyDeclared := t.game.VictorDeclared
	checker := newVictoryChecker(t.game)
	var survivors []*Player
	for _, player := range t.game.Players {
		if err := checker.checkForVictor(player); err != nil {
			t.log.Error("error while checking for victory", slog.Any("err", err))
			return
		}
		score := player.GetScore()
		if score.Planets+score.UnarmedShips+score.EscortShips+score.CapitalShips > 0 {
			survivors = append(survivors, player)
		}
	}
	if alreadyDeclared || len(t.game.Players) < 2 || t.game.YearsPassed() < t.game.Rules.ShowPublicScoresAfterYears {
		return
	}
	if len(survivors) == 1 {
		survivors[0].Victor = true
	}
	for _, player := range t.game.Players {
		if !player.Victor {
			continue
		}
		t.game.VictorDeclared = true
		t.log.Debug("you are victorious your majesty!", slog.Int("Player", player.Num))
		for _, other := range t.game.Players {
			messager.playerVictory(other, player)
		}
	}
}

func (t *turnGenerator) checkDeath() {
	for _, player := range t.game.Players {

		numPlanets := 0
		numFleets := 0
		numColonists := 0
		for _, planet := range t.game.Planets {
			if planet.PlayerNum == player.Num {
				numPlanets++
				numColonists += planet.GetPopulation()
			}
		}

		for _, fleet := range t.game.Fleets {
			if fleet.PlayerNum == player.Num && !fleet.Delete {
				numFleets++
				numColonists += fleet.Cargo.Colonists * 100
			}
		}

		// tell players they are dead
		if numPlanets == 0 && numFleets == 0 {
			// let everyone know this player died
			for _, otherPlayer := range t.game.Players {
				messager.playerDead(otherPlayer, player)
			}
			t.log.Debug("player is dead",
				slog.Int("Player", player.Num),
				slog.String("PlayerName", player.Name),
				slog.String("Race", player.Race.PluralName),
			)
		} else if numPlanets == 0 && numFleets > 0 {
			messager.playerNoPlanets(player, numColonists)
			t.log.Debug("player has no planets",
				slog.Int("Player", player.Num),
				slog.String("PlayerName", player.Name),
				slog.String("Race", player.Race.PluralName),
				slog.Int("NumColonists", numColonists),
			)
		}
	}

}
